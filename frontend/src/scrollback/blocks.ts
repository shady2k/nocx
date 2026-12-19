// DOM scrollback block manager.
// Creates, freezes, and manages DOM command blocks in the scrollback area.
// Flat warp-style design (P0-1): no card borders, dividers between blocks,
// subtle background tint on hover/select.

import type { CommandSnapshotStore } from '../command-snapshot'
import type { BlockOutputStart } from '../generated/block.outputStart'
import type { ScreenSnapshot } from '../cell-model'
import type { BlockClosed } from '../generated/block.closed'
import {
  loadedRowRanges,
  paintUnreadableRows,
  storedBlockRowsText,
  type StoredBlockRows,
} from './block-rows'
import { wordRangeIn } from '../word-selection'
import { insideLiveRegion } from '../live-region'
import { createSecretChipUnresolved } from '../ui/secret-chip'
import type {
  AgentRunToolCallSettled,
  AgentRunToolCallStarted,
  AgentToolSummary,
} from '../generated/agent.runToolCall'
import type { Caused } from '../generated/ledger.get'
import type { ToolResult } from '../restore-client'
import {
  refreshStepLabels,
  resultLossLabel,
  stepStatus,
  stepTrigger,
  type StepInspection,
} from './step-inspection'
import { paintedRowText } from '../painter/paint-row'
import { createDisclosure, type Disclosure } from '../ui/disclosure'
import { BlockNotice, type BlockNoticeState } from '../ui/block-notice'
import { blockCommandTextOf } from './block-receipt'
import { PersonMessage, type PersonMessageState } from '../ui/person-message'
import { reasoningStartsExpanded } from '../reasoning-expanded'
import { showToast } from '../ui/toast'
import { findReferences } from '../secret-reference'
import { commandFragment } from '../command-text'
import { KIND_LABELS, type SecretKind } from '../secret-kind'
import type { ExecutionAttempt } from '../lifecycle/state'

/** The block's own elapsed time, in milliseconds, from the backend's duration
 *  or its timestamps when no duration was recorded (ADR-tqjt5rkk) — the interval
 *  the header prints and the figure the composer's departure is decided on.
 *
 *  NOT the renderer's clock: a completion reaches the renderer well after the
 *  command ended, so `performance.now()` between two facts measures the wire,
 *  not the command. These timestamps land where the command ran.
 *
 *  Null when either is missing: a fact or a restored record that cannot say how
 *  long the command ran prints no duration, and the composer treats it as long
 *  (a composer the product has no evidence to keep must not be kept). */
export function attemptBlockMs(attempt: ExecutionAttempt): number | null {
  if (attempt.durationMs !== undefined) return attempt.durationMs
  if (attempt.startedAt === undefined || attempt.completedAt === undefined) return null
  const ms = Date.parse(attempt.completedAt) - Date.parse(attempt.startedAt)
  return Number.isFinite(ms) ? ms : null
}
import type { CommandAuthor } from '../command-ledger'
import { createAnswerBody, type AnswerBody } from './answer-body'
import { toolCallTitle } from './tool-call-title'
import { paintShellInto } from './shell-paint'
import { elapsedLabels, personMessageLabels, secretChipTitles } from '../i18n/kit-labels'
import { decorateLinks } from '../terminal-links/decorate'
import { cwdLabel } from '../cwd-label'
import { createBadge } from '../ui/badge-element'
import { createMeta, createMetaSeparator, updateMeta, type MetaOptions } from '../ui/meta'
import { createSpinner } from '../ui/spinner-element'
import {
  createCommandBlockFrame,
  createCommandSuccess,
  setHeaderInProgress,
  setCommandBlockFrameVariant,
} from '../ui/command-block-frame'
import { markShellCommand } from '../ui/shell-command'
import { createAppVisibility, type AppVisibility } from '../app-visible'
import { createComponent, createEffect, createRoot } from 'solid-js'
import { render } from 'solid-js/web'
import { ContextMenu, type ContextMenuItem } from '../ui/context-menu'
import { createIconButton } from '../ui/icon-button-element'
import { createButton } from '../ui/button-element'
import {
  AlertTriangleIcon,
  ArrowDownUpIcon,
  ChevronRightIcon,
  CopyIcon,
  iconElement,
  MoreIcon,
  PinIcon,
  PauseIcon,
  SquareIcon,
} from '../ui/icons'
import {
  createPromptContext,
  updatePromptContext,
  type PromptContextFacts,
} from '../ui/prompt-context'
import { locale, t } from '../i18n/locale-model'
import { formatElapsed, formatExactMs } from '../ui/format-time'
import { appendAgentFacts, type AgentUsage } from './agent-facts'
// ── Clipboard helper ────────────────────────────────────────────────────────

async function copyToClipboardImpl(text: string): Promise<void> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text)
      return
    } catch {
      // Fall through to the browser's legacy copy path.
    }
  }

  // eslint-disable-next-line nocx/no-raw-controls -- not a control: an off-screen buffer for the legacy execCommand('copy') path when navigator.clipboard refuses. A second clipboard implementation beside ClipboardAccess; nocx-6cdiq.
  const ta = document.createElement('textarea')
  ta.value = text
  ta.style.position = 'fixed'
  ta.style.left = '-9999px'
  document.body.appendChild(ta)
  ta.select()
  try {
    if (!document.execCommand('copy')) throw new Error('clipboard refused')
  } finally {
    document.body.removeChild(ta)
  }
}

function clipboardFallback(text: string): void {
  void copyToClipboardImpl(text).catch(() => {})
}

/** Shared clipboard seam for the kit controls mounted in imperative blocks. */
export function copyToClipboard(text: string): Promise<void> {
  return copyToClipboardImpl(text)
}

// ── The block's close (nocx-2v80t.3.27, ADR-0066, ADR-0074) ─────────────
// A command's end reaches the pane twice: the authenticated COMPLETION,
// which says how it ended, and the backend's block.closed, which says its
// rows are whole — the backend has met the completion with the end marker
// in the terminal stream (the rendezvous ADR-0066 moved beside the
// emulator). The LOGICAL freeze (status, exit code, duration) lands on the
// completion; the VISUAL freeze — the block closing on screen — lands when
// both have arrived, in either order. Nothing the renderer sees in the
// stream takes part: a second owner of that rendezvous is what left a block
// running forever whenever the renderer missed the fence.
//
// Every path that ENDS a block the backend knows about closes it the same
// way (nocx-2v80t.3.30): the completion, the environment entry, and the
// attempt gone unknown each land their logical freeze at once and wait for
// block.closed (`_closeOnBackend`). Two paths close at once because nothing
// could ever send block.closed for them to this pane, each named where it
// happens: a block never bound to an attempt (`abandonUnbound` — the
// backend has no entry to name it by), and every block of a session this
// pane has let go of (`settleWithoutBackend` — the session that would say
// it is gone).

/** Upper bound on rows held for an entry whose block has not bound yet
 *  (`_pendingStoredRows`). A block.grew/closed notification can arrive
 *  before `bindAttempt` names the block it belongs to, and the pending
 *  entry is ordinarily drained the moment binding happens — but binding
 *  never happens for an attempt whose running fact is refused, lost, or
 *  never reaches this pane, and nothing else ever visits the entry to
 *  remove it. A small ring bounds these unbound row pages: a
 *  session has few blocks racing their own binding at once, so bounding it
 *  costs nothing a real session would notice and stops an unbound entry
 *  from being held forever. */
const MAX_PENDING_STORED_ROWS = 8

/** A block status that has left `running` — the terminal set the DOM
 *  freeze and the block record share. The LOGICAL freeze produces it and
 *  hands it to the VISUAL freeze, so serialization is typed to follow a
 *  terminalized record. `cancelled` (nocx-9bpeq.19) is the live path's own
 *  outcome for a stopped command — unlike `unreconciled`, which the LIVE
 *  path can never produce, this one now can: `freezeFromAttempt` derives it
 *  from `BlockRecord.stopRequested`, never from the exit code alone. */
export type FrozenStatus = 'success' | 'failure' | 'cancelled' | 'entered' | 'unknown'

/** Where a block is, as its HEADER reports it (nocx-hoeq3).
 *
 *  `settled` is the one that had to be named. It means: this block is
 *  finished and it has NO OUTCOME OF ITS OWN — a run of prose, a tool call
 *  announced but not judged here, a restored block whose outcome is stated
 *  elsewhere. It used to be spelled `success`, because nothing read the
 *  value and any settled-looking status would do. That stopped being true
 *  the moment the header derived a terminal chip from the status, which is
 *  what the group's one owner below does: a block spelled `success` would
 *  state an outcome it does not have. */
type HeaderStatus =
  | 'running'
  | 'waiting'
  | 'settled'
  | 'cancelled'
  // `unreconciled` is the THIRD STATE (nocx-k6p18.5), and it is deliberately
  // here rather than in FrozenStatus: the LIVE path can never produce it. It
  // arrives only from the store, on a restored block whose session was carried
  // over from a previous coordinator and could not be asked about — so a block
  // built with it has its rows fixed, like every other built status, and the
  // one thing it must never do is claim an outcome. `unknown` claims one from
  // the finished end ("this did not finish") and `running` from the other; a
  // command whose host nobody could reach is neither.
  | 'unreconciled'
  | FrozenStatus

/** The statuses a BUILT block can be handed — everything a header knows
 *  except `running`, which belongs to createRunningBlock's element and never
 *  to a block built with its rows already fixed. */
type BuiltStatus = Exclude<HeaderStatus, 'running'>

// ── Block kind ─────────────────────────────────────────────────────────────

/** A block's content grammar (nocx-ex636, ADR-0040). The FRAME — a header, a
 *  body, selection, the overflow menu — is shared by every block; the
 *  grammar is not. A question is prose and a command is a command line, and a
 *  fifth kind must declare itself in the rules table instead of inheriting
 *  the command's rules by accident.
 *
 *  `text` and `tool` are what a TURN is made of (ADR-0040): its children are
 *  the causal sequence, top to bottom, and each one is an ordinary block with
 *  its own id, its own selection and its own place in the order. A `text`
 *  block is one run of assistant prose, and a `tool` block is one call that
 *  opened no block of its own — the command a `run` call opened is not a
 *  third kind, it is a `command`, because that is what it is. */
export type BlockKind = 'command' | 'ask' | 'text' | 'tool'

function nonEmptyLabel(value: string | null | undefined, fallback: string): string {
  if (value === undefined || value === null || value.trim() === '') return fallback
  return value
}

/** The rules the owner named — highlighting, wrapping, the status
 *  vocabulary — read from ONE table, keyed by the kind the block declared.
 *  No call site checks "is this an answer", and no builder defaults to the
 *  command rules. */
export interface BlockKindRules {
  /** Whether the block draws a HEADER at all.
   *
   *  A run of prose does not, and that is the point of ADR-0040: there is
   *  nothing to name it — the intent was the question — and a header
   *  repeating the question is the `continued` badge this ADR deleted. The
   *  block is still a real block: it has an id, it selects, and it holds a
   *  seat in the turn's order. Only the header is not drawn.
   *
   *  A kind with no header also has no ⋮, because the ⋮ lives in it. */
  readonly header: boolean
  /** The header's text is a command line: shell-highlight it. A question,
   *  and the name of a tool call, are prose and never run through the lexer. */
  readonly highlightHeader: boolean
  /** The class the body element carries — the CSS owner of the wrap
   *  policy: `.cmd-output` freezes rows at the terminal grid width
   *  (nocx-juau), `.cmd-output-ask` wraps prose at the block's width.
   *
   *  NULL for a kind that has no body at all. A tool call is a header and
   *  nothing else: its result has an owner already (the ledger's attempt),
   *  and a body class declared for a body that never exists is a rule
   *  nobody can check. Handing such a block output is a loud failure, not a
   *  silent guess at which class to use. */
  readonly outputClass: string | null
  /** The human-readable label used when this block appears in a marked-block
   *  row. Empty text is not a label: the row is the only thing identifying
   *  the block a person is about to dismiss, so every kind owns a fallback. */
  readonly label: (blockEl: HTMLElement) => string

  /** The header's status vocabulary. The command kind has none — its
   *  header states are the record's and render structurally (spinner,
   *  duration, exit chips). The ask kind names its lifecycle with words:
   *  in progress, then the terminal word from the close path. */
  readonly statusChips: {
    /** Shown while the work is in progress — the ask block says it is
     *  thinking until the first delta lands. Kept SHORT: it sits beside
     *  the live pulse, which is what carries "something is happening", so
     *  the word only has to name what the pulse is about. */
    readonly inProgress: string
    readonly done: string
    readonly failed: string
    readonly cancelled: string
  } | null
  /** WHAT THE HEADER'S RIGHT-HAND GROUP HOLDS when the block has settled,
   *  and in what order (nocx-hoeq3).
   *
   *  Here rather than at the call sites because there are two of them and
   *  they were hundreds of lines apart: the builder filled the group for a
   *  command, and the answer flow's close filled it again for a turn. They
   *  agreed on nothing except by accident — the turn's chip was missing the
   *  `-ok`/`-fail` modifier, and the turn had no duration chip at all
   *  because it was built with `durationMs = null` and never given one. The
   *  owner saw the result as two headers whose chips differ in number and
   *  placement, which is what they were.
   *
   *  A kind that declares nothing here does not get the command's group by
   *  default; it fails in blockKindRules like every other rule. */
  readonly headerRight: HeaderRightRules
}

/** The right-hand group's per-kind rules. */
interface HeaderRightRules {
  /** The slots the group holds, in DOM order. A slot renders nothing when
   *  the block has no such fact — no duration known, no outcome here — so
   *  the order is stable whether one chip is drawn or both. */
  readonly chips: readonly HeaderChipSlot[]
  /** The block's outcome as this kind SAYS it, or null when the block has
   *  none of its own: still running, still waiting, or settled with its
   *  outcome stated elsewhere.
   *
   *  The two kinds read different facts on purpose, and that is the whole
   *  of what is per-kind here (nocx-ex636). A command's outcome is the
   *  shell's exit code and its words are the shell's. A turn's outcome is
   *  the run's terminal status and its words are its own — an answer is not
   *  a command's output and does not borrow "ok". The CHIP the two produce
   *  is one chip, built once, below. */
  readonly terminal: (outcome: BlockOutcome) => TerminalOutcomeSpec | null
}

/** One slot in the header's right-hand group. */
type HeaderChipSlot = 'duration' | 'terminal'

/** The facts a settled block's header decides its terminal chip from. */
interface BlockOutcome {
  readonly status: BuiltStatus
  /** The shell's code, and null for everything that is not a shell command
   *  — which is what the store sends for an assistant turn, because the
   *  exit code lives in the shell arm of an entry's payload and a turn has
   *  no shell arm (content.ShellExitCodeOf). */
  readonly exitCode: number | null
}

/** How a settled block ended, as its kind SAYS it (nocx-hoeq3, nocx-9bpeq.6).
 *  The outcome goes on the block (`data-outcome`) whatever it is; the WORD is
 *  rendered only when it is news — success is silent (spec 2026-09-14 §3.1). */
interface TerminalOutcomeSpec {
  readonly outcome: 'success' | 'failure' | 'cancelled'
  readonly text: string
}

/** The ask kind's words, named once so the in-progress chip and the terminal
 *  chip cannot drift apart: they are one vocabulary. */
const ASK_STATUS_CHIPS = {
  inProgress: 'thinking',
  done: 'completed',
  failed: 'failed',
  cancelled: 'stopped',
} as const

const BLOCK_KIND_RULES: Record<BlockKind, BlockKindRules> = {
  command: {
    header: true,
    highlightHeader: true,
    outputClass: 'cmd-output',
    label: (blockEl) =>
      nonEmptyLabel(
        blockEl.dataset.recordedCommand,
        nonEmptyLabel(
          blockEl.querySelector<HTMLElement>('.cmd-header-text')?.textContent,
          '(empty command)',
        ),
      ),
    statusChips: null,
    headerRight: {
      // Word before duration (spec 2026-09-15 §4: "Exit 1 · 1.2s", not
      // "1.2s Exit 1") — the array IS the DOM order settleBlockOutcome
      // renders in, so this is the one place that decides it.
      chips: ['terminal', 'duration'],
      terminal: ({ status, exitCode }) => {
        // An 'entered' block froze on environment entry (N6): it carries no
        // exit code and must never paint success or failure, whatever code
        // the local D later delivers to the ledger. An 'unreconciled' block
        // is the same refusal for a different reason (nocx-k6p18.5): nobody
        // could be asked whether it is still running, so an outcome chip
        // would be an answer this build does not have. Both are listed
        // explicitly rather than left to the exitCode check below, because
        // the rule is about the STATUS and a later exit code arriving must
        // not silently start painting one.
        if (status === 'entered' || status === 'unreconciled' || exitCode === null) return null
        // A command the person stopped is cancelled, never failed
        // (nocx-9bpeq.19, spec 2026-09-14 §3.1/§3.3): the danger tint and
        // the bar are for a program's OWN failure, and SIGINT's 130 (or the
        // escalation ladder's own 143/137) is not that just because it is
        // nonzero. `status` already carries the answer here — the block was
        // built or frozen as 'cancelled' by the one place that knows
        // (BlockManager.freezeFromAttempt) — so this checks it before ever
        // looking at the code.
        if (status === 'cancelled') return { outcome: 'cancelled', text: 'Stopped' }
        // Capital E (spec 2026-09-15 §4): the status group now reads in the
        // mono face beside the command line, where a lowercase word read as
        // a stray shell token rather than as the header's own word.
        return exitCode === 0
          ? { outcome: 'success', text: 'ok' }
          : { outcome: 'failure', text: `Exit ${exitCode}` }
      },
    },
  },
  ask: {
    header: true,
    highlightHeader: false,
    outputClass: 'cmd-output cmd-output-ask',
    label: (blockEl) =>
      nonEmptyLabel(
        blockEl.querySelector<HTMLElement>('.cmd-header-text')?.textContent,
        '(empty question)',
      ),
    statusChips: ASK_STATUS_CHIPS,
    headerRight: {
      // Word before duration — see the command kind's own chips above.
      chips: ['terminal', 'duration'],
      // From the STATUS, never from the exit code. A turn's outcome is the
      // run's, and the store sends no exit code for one; deriving the chip
      // from the code left a restored turn saying nothing at all about
      // whether it finished, while the live one said `completed` from a
      // second construction (nocx-hoeq3).
      terminal: ({ status }) => {
        if (status === 'success') return { outcome: 'success', text: ASK_STATUS_CHIPS.done }
        if (status === 'failure') return { outcome: 'failure', text: ASK_STATUS_CHIPS.failed }
        if (status === 'cancelled')
          return { outcome: 'cancelled', text: ASK_STATUS_CHIPS.cancelled }
        return null
      },
    },
  },
  // One run of assistant prose (ADR-0040). No header — see `header` above —
  // and the same wrapping body a whole answer used to have, because it IS
  // that body: what changed is that a turn now has several of them in order
  // rather than one string with offsets cut into it.
  text: {
    header: false,
    highlightHeader: false,
    outputClass: 'cmd-output cmd-output-ask',
    label: (blockEl) =>
      nonEmptyLabel(blockEl.querySelector('.cmd-output')?.textContent, '(empty answer)'),
    statusChips: null,
    headerRight: { chips: [], terminal: () => null },
  },
  // One tool call that opened no block of its own (ADR-0040). It is a HEADER
  // and nothing else: the header names the tool and the arguments it ran on,
  // which is what tells two calls of one tool apart, and the call's result
  // has an owner already (the ledger's attempt). The name is prose and never
  // goes through the shell lexer — `blocks.read sessionId=… blockId=…` is
  // not a command line and colouring it as one would say it is.
  //
  // No terminal chip either: the announcement is that the call HAPPENED, and
  // whether it succeeded belongs to the attempt. A chip here would be a
  // second, later-arriving owner of an outcome this surface never receives.
  tool: {
    header: true,
    highlightHeader: false,
    outputClass: null,
    label: (blockEl) =>
      nonEmptyLabel(
        blockEl.querySelector<HTMLElement>('.cmd-header-text')?.textContent,
        '(unnamed tool call)',
      ),
    statusChips: null,
    headerRight: { chips: [], terminal: () => null },
  },
}

/** A kind's rules, or a loud failure: a kind that declares nothing must
 *  never inherit the command rules by default (nocx-ex636). */
export function blockKindRules(kind: BlockKind): BlockKindRules {
  const rules = BLOCK_KIND_RULES[kind]
  if (!rules) throw new Error(`unknown block kind: ${String(kind)}`)
  return rules
}
// ── Block model ────────────────────────────────────────────────────────────

/** The handle the ask surface drives one answer block with (nocx-x8s2.2).
 *  The answer is NOT terminal screen output — it arrives as plain text over the
 *  control plane — so the body is rendered as escaped term-lines (the
 *  flow's one text vocabulary). The handle is the ONLY way the block's
 *  body and status change; the ask surface never touches the block DOM
 *  directly. */
export interface AnswerBlockHandle {
  readonly id: number
  readonly el: HTMLElement
  /** Append one streamed chunk (agent.runDelta text) to the turn's prose.
   *  `this: void` — the target holds the handle and calls the method
   *  detached from any receiver (unbound-method contract).
   *
   *  `blockId` is the `text` child the chunk belongs to — the store's own
   *  block, off agent.runDelta. A chunk naming a DIFFERENT block than the
   *  one being written opens the next run of prose, which is how the turn
   *  gets its several runs; the boundary is the BACKEND's and is never
   *  worked out here (ADR-0040: while the cut was the renderer's, the live
   *  path and the restore each computed it and could drift).
   *
   *  Omitted for a sentence the RENDERER writes into the flow — the dropped
   *  -deltas notice is the only one — which continues whatever run is open
   *  rather than declaring a boundary of its own. */
  append(this: void, text: string, blockId?: string): void
  /** Draw one tool call (agent.runToolCall) as a CHILD of the turn, in the
   *  seat it arrived at (ADR-0040). Never a top-level block: the call
   *  belongs to the turn that made it, and its position among the turn's
   *  children is what says when it happened.
   *
   *  A call that opened a block draws NO child of its own — the block the
   *  command opened is the account of it, and it takes the next seat.
   *
   *  Idempotent per action entry. An approved egress resume can announce
   *  another execution of the same action. */
  toolCall(this: void, call: AnswerToolCall): void
  settleTool(
    this: void,
    actionEntryId: AgentRunToolCallSettled['actionEntryId'],
    summary: AgentToolSummary,
  ): boolean
  hasRunningTools(this: void): boolean
  finishTools(this: void, caused?: readonly Caused[]): void
  /** Append one chunk of the model's thinking (agent.runReasoning) — into
   *  its own collapsed note, never into the answer text (nocx-s92so). The
   *  note is created at the FIRST chunk, so a model that returns no
   *  reasoning renders nothing at all. */
  reasoning(this: void, text: string): void
  /** Draw one line the TURN states about ITSELF, as a child in the seat it
   *  arrived at — a standing answer that was just saved, and what can be
   *  done about it (nocx-2019q). It is not part of the model's answer and
   *  never enters the prose: the run of text being written is ENDED first,
   *  so a delta arriving afterwards opens a new run BELOW the line rather
   *  than continuing one above it and reading as though it came first.
   *
   *  The notice is handed back so the caller can restate it in place when
   *  an action changes what it says. */
  notice(this: void, state: BlockNoticeState): BlockNotice
  /** Draw a message the PERSON sent while this turn was being written, in the
   *  seat it was sent at — one turn, one block (ADR-anntnxdj decision 4). The
   *  run of prose in flight is ended first, so the model's next words open a
   *  new run BELOW it rather than continuing one above it and reading as
   *  though they came first.
   *
   *  Only a message the run ACCEPTED is drawn: the surface calls this after the
   *  backend answered, and `state` says what became of it — into this turn, or
   *  kept to be asked once it ends (ADR-anntnxdj decision 4). A kept message is
   *  drawn here too, marked, because this is where the person sent it; its
   *  question opens a block of its own later. */
  steer(this: void, text: string, state?: PersonMessageState): PersonMessage
  /** Close the block: success, failure with a renderable reason, or the
   *  distinct cancelled outcome shown as "stopped". */
  close(
    this: void,
    status: 'success' | 'failure' | 'cancelled',
    error?: string,
    model?: string,
    usage?: AgentUsage,
  ): void
}

/** The effect classes the ledger names (content.Effect), read off the STARTED
 *  branch of the wire type the schema generates rather than restated here — a
 *  second copy of a closed set is a set that disagrees with the wire the day
 *  one of them grows a member. The closing branch carries no effect: the step's
 *  attempt was already classified when it was announced (ALX-2838). */
type ToolCallEffect = AgentRunToolCallStarted['effect']

/** One tool call as the turn draws it — the wire's facts
 *  (contracts/agent.runToolCall.schema.json), narrowed to what this surface
 *  needs. Deliberately no result ON THE WIRE: it has an owner already — the
 *  action entry's own body, which `actionEntryId` below is the handle to,
 *  and for the run tool the block the command really opened. */
export interface AnswerToolCall {
  callId: string
  tool: string
  effect: ToolCallEffect
  /** What the model asked for, as the tool's schema validated it. This is
   *  what NAMES the call: the tool and the derived resource are the same for
   *  two calls of one session-scoped tool, and the arguments are what tell
   *  them apart (ADR-0040). */
  args?: Record<string, unknown>
  resource?: { kind: string; id: string }
  /** Whether this call's work becomes a BLOCK of its own — the tool
   *  declaration's fact, off the wire (ADR-0040). True and the turn draws
   *  NO child for the call: the block the command opened is the account of
   *  it and takes the next seat. False and the call's own child is the only
   *  thing that says it occurred.
   *
   *  Never derived here from `tool`: which tools open blocks is a fact of
   *  the tool table (internal/agenttools), and a renderer holding its own
   *  copy would disagree with it the day a tool is added — the same reason
   *  the effect beside it is sent rather than inferred (ADR-0028 decision
   *  4). */
  opensBlock: boolean
  /** The LEDGER action entry this call's attempt was recorded under. The
   *  handle a "show me what it returned" reaches through, rather than a
   *  second copy of the bytes on the wire (contracts/agent.runToolCall) —
   *  the call's result is the action entry's own body (nocx-hp8p2.13).
   *  Optional here for the same reason `args` is: this is the renderer's
   *  narrowed view, and an embedding that carries no id simply draws no
   *  expansion. */
  actionEntryId?: string
}

export type ToolResultSource = (actionEntryId: string) => Promise<ToolResult>

type ToolStepOutcome = AgentToolSummary['outcome'] | 'running'
const toolSummaries = new WeakMap<
  HTMLElement,
  { outcome: ToolStepOutcome; summary?: AgentToolSummary }
>()

export function placeCommandStep(
  block: HTMLElement,
  trigger: HTMLButtonElement,
  holdReaderPlace?: (mutate: () => void) => void,
): void {
  block.dataset.agentCommandStep = ''
  const header = block.querySelector(':scope > .cmd-header')
  const right = header?.querySelector('.cmd-header-right')
  if (!right) return
  placeHeaderChip(right, trigger)
  if (block.classList.contains('cmd-block-running')) return
  const fold = createButton({
    label: t('scrollback.step.collapseOutput', 'Collapse output'),
    variant: 'ghost',
    size: 'sm',
    onClick: () => {
      const folded = block.hasAttribute('data-step-output-folded')
      const toggle = (): void => {
        block.toggleAttribute('data-step-output-folded', !folded)
        fold.setAttribute('aria-expanded', String(folded))
        fold.textContent = folded
          ? t('scrollback.step.collapseOutput', 'Collapse output')
          : t('scrollback.step.expandOutput', 'Expand output')
      }
      if (holdReaderPlace) holdReaderPlace(toggle)
      else toggle()
    },
  })
  fold.dataset.blockControl = ''
  fold.classList.add('cmd-step-output-toggle')
  fold.setAttribute('aria-expanded', 'true')
  placeHeaderChip(right, fold)
}

export function enableToolInspection(
  row: HTMLElement,
  args: Record<string, unknown>,
  read: () => Promise<ToolResult>,
  inspect: (step: StepInspection) => void,
): void {
  const label = row.querySelector(':scope > .cmd-header > .cmd-header-text')
  if (!label) return
  const title = label.textContent ?? ''
  const trigger = stepTrigger(
    {
      kind: 'tool',
      owner: row,
      title: () => title,
      read,
      facts: () => {
        const state = toolSummaries.get(row)
        return {
          outcome: state?.outcome,
          startedAt: state?.summary?.startedAt,
          durationMs: state?.summary?.durationMs,
          tool: row.dataset.tool,
          payload: JSON.stringify(args, null, 2),
          notice: state?.summary?.truncated
            ? resultLossLabel[state.summary.truncated]()
            : undefined,
        }
      },
    },
    inspect,
    '',
  )
  const titleRow = document.createElement('div')
  titleRow.className = 'cmd-step-title'
  label.replaceWith(titleRow)
  trigger.appendChild(label)
  titleRow.appendChild(trigger)
}

const toolStepSymbol: Record<AgentToolSummary['outcome'], string> = {
  success: '✓',
  failure: '✗',
  interrupted: '—',
  unknown: '?',
}

/** The live and replay paths fill the same three cells from the recorded step. */
export function drawToolSummary(
  row: HTMLElement,
  outcome: ToolStepOutcome,
  summary?: AgentToolSummary,
): void {
  toolSummaries.set(row, { outcome, summary })
  row.dataset.toolOutcome = outcome
  // THE BADGE WEARS THE OUTCOME (nocx-gqsk9). It used to be `info` for every
  // tool row whatever happened, so a failed call's badge said the same thing
  // as a successful one's and only the glyph on the far edge disagreed.
  const badge = row.querySelector<HTMLElement>(':scope > .cmd-header .cmd-step-trigger .ui-badge')
  if (badge) {
    badge.dataset.tone =
      outcome === 'failure'
        ? 'danger'
        : outcome === 'running' || outcome === 'success'
          ? 'info'
          : 'neutral'
  }
  const status = stepStatus[outcome]()
  const preview = summary?.preview
  row.querySelector('.cmd-tool-preview')?.remove()
  if (summary?.truncated) row.dataset.toolTruncated = summary.truncated
  else delete row.dataset.toolTruncated
  if (preview) {
    const cell = createMeta([preview], { tone: 'muted' })
    cell.classList.add('cmd-tool-preview')
    row.querySelector(':scope > .cmd-header > :is(.cmd-step-title, .cmd-header-text)')?.append(cell)
  }
  const right = row.querySelector(':scope > .cmd-header > .cmd-header-right')
  right?.querySelector('.cmd-tool-status')?.remove()
  const cell = document.createElement('span')
  cell.className = 'cmd-tool-status'
  if (outcome === 'running') {
    cell.appendChild(createSpinner({ label: status, size: 'sm' }))
  } else {
    const mark = createMeta([outcome === 'unknown' ? status : toolStepSymbol[outcome]], {
      tone: outcome === 'failure' ? 'danger' : 'muted',
      title: status,
    })
    mark.setAttribute('aria-label', status)
    cell.appendChild(mark)
    // A CROSS ALONE DOES NOT SAY "FAILED" (nocx-gqsk9). The glyph is the
    // matrix's indicator, but a person scanning a turn should not have to open
    // the inspector to learn what it means; the word is redundant on screen
    // and dropped under the narrow breakpoint, where the room is the title's.
    if (outcome === 'failure') {
      const word = createMeta([status], { tone: 'danger' })
      word.classList.add('cmd-tool-status-word')
      cell.appendChild(word)
    }
    const duration = summary?.durationMs
    if (duration != null) {
      cell.appendChild(durationMeta(formatElapsed(duration, elapsedLabels()), duration))
    }
  }
  if (summary?.truncated) {
    const title = resultLossLabel[summary.truncated]()
    const incomplete = createMeta(['!'], { tone: 'muted', title })
    incomplete.setAttribute('aria-label', title)
    cell.appendChild(incomplete)
  }
  right?.prepend(cell)
}

/** One answer block's bookkeeping (nocx-x8s2.2): the question it answers
 *  and its DOM element. Deliberately NOT a BlockRecord — no live-cell range,
 *  no freeze lifecycle; the command paths must never see it. */
interface AnswerBlockRecord {
  id: number
  question: string
  el: HTMLElement
}

export type BlockScreenAnchor = NonNullable<BlockClosed['screenAnchor']>

/** Build a revision- and buffer-qualified absolute cursor anchor from one
 * accepted backend frame. Never reconstruct its identity from a later frame. */
export function blockScreenAnchor(snapshot: ScreenSnapshot): BlockScreenAnchor | null {
  const row = snapshot.state.baseRow + snapshot.cursor.y
  if (
    !Number.isSafeInteger(row) ||
    row < 0 ||
    !Number.isSafeInteger(snapshot.revision) ||
    snapshot.revision < 0 ||
    !Number.isSafeInteger(snapshot.geometry.cols) ||
    snapshot.geometry.cols < 1 ||
    !Number.isSafeInteger(snapshot.geometry.rows) ||
    snapshot.geometry.rows < 1
  )
    return null
  return {
    row,
    screenRevision: snapshot.revision,
    bufferKind: snapshot.state.bufferKind,
    bufferInstance: snapshot.state.bufferInstance,
    cols: snapshot.geometry.cols,
    rows: snapshot.geometry.rows,
  }
}

function comparableCloseRow(
  start: BlockScreenAnchor | undefined,
  end: BlockScreenAnchor | null | undefined,
): number | null {
  if (
    !start ||
    !end ||
    end.screenRevision < start.screenRevision ||
    end.bufferKind !== start.bufferKind ||
    end.bufferInstance !== start.bufferInstance ||
    end.cols !== start.cols ||
    end.rows !== start.rows
  )
    return null
  return end.row
}

export interface BlockRecord {
  /** The same running header even while the controller seats it outside el.
   *  Cleared after visual freeze; the frozen header belongs to el again. */
  header?: HTMLElement
  stepTrigger?: HTMLButtonElement
  stepStartedAt?: number
  id: number
  command: string
  cwd: string
  /** Who submitted the command — the minted author from the submitting
   *  target (design §3.1, nocx-iadtt), defaulting to the human's shell
   *  for a shell-originated block. The header renders the mark from this;
   *  the freeze path reuses it, so the mark survives the running → frozen
   *  replacement. */
  author: CommandAuthor
  /** Duration in ms: C marker to D marker. */
  durationMs: number | null
  /** Local fallback clock for this card, independent of a later live owner. */
  startedAt?: number
  exitCode: number | null
  /** Presentation state. 'entered' = frozen on environment entry (N6):
   *  neither success nor failure, no exit code — the block the ssh command
   *  froze into when the remote session began. 'unknown' = the bound
   *  attempt was abandoned (ADR-0024 §5): frozen, never successful, no
   *  reported exit code. 'cancelled' = the person stopped it (nocx-9bpeq.19)
   *  — SIGINT's 130 and the escalation ladder's own 143/137 are otherwise
   *  indistinguishable from the program's own failure, since the backend's
   *  completion fact (contracts/lifecycle.changed.schema.json's `attempt`)
   *  states only `exitCode`, never a cause. */
  status: 'running' | 'success' | 'failure' | 'cancelled' | 'entered' | 'unknown'
  /** The running signals a PARKED block suppressed, and which of them the
   *  person's keyboard was on — put back by `unparkBlock` (ALX-2804).
   *
   *  A parked block is one whose command is still UNRESOLVED: the pane's
   *  editor is back at its prompt while the attempt it is bound to stays
   *  open, so the block may neither claim to run nor carry an outcome. The
   *  signals that make the claim — the kit spinner, the `Running` word and
   *  the controls that answer only for the seated block — are HIDDEN rather
   *  than removed (`[hidden]` is `display: none`, base.css): a control the
   *  person's keyboard is standing on stays the same node, so the delayed
   *  start puts the same one back and never a rebuilt twin. The duration and
   *  its separator are the TICKER's and are removed, because `_startTicker`
   *  builds them again from the original start (a restored node would leave
   *  two figures).
   *
   *  Undefined for every block that is not parked, which is every block
   *  until the kernel says its editor is ready while its attempt is open. */
  parkedSignals?: {
    readonly nodes: readonly HTMLElement[]
    readonly focused: HTMLElement | null
  }
  /** Whether THIS block's running command was sent a stop request through
   *  nocx (nocx-9bpeq.19) — the Stop button or the ⋮ menu's Stop item,
   *  never Ctrl+C's plain interrupt. Recorded by terminal-content.ts's
   *  `signalActiveCommand` at the moment the gesture fires, before the
   *  round trip: the backend states no "stopped by request" fact on a
   *  completed attempt, and the completion notification can reach the
   *  renderer before the signal call's own response does over the same
   *  connection, so waiting for a confirmed `delivered` would still race a
   *  freeze that got there first. Reverted to false when the backend did
   *  NOT take the request — `unsupported`, `unreconciled`, `nothing-running`
   *  — so a stop that never happened cannot mislabel this block's real,
   *  possibly much later, completion. It is KEPT for `held` (nocx-zas0d),
   *  which is the backend saying it accepted the Stop and is holding the
   *  byte until the shell has begun the command: the completion that stop
   *  causes is SIGINT's 130, and reverting here would paint it as the
   *  program's own failure. Read once, by `freezeFromAttempt`, to turn a
   *  nonzero exit into `cancelled` instead of `failure` — and OUTRANKED there
   *  by the attempt's own `signalDelivery` whenever the backend has one, which
   *  is what makes this mark a fallback for the request path's synchronous
   *  `delivered` rather than the last word (nocx-zas0d, review of 6830b43d,
   *  major 2). */
  stopRequested: boolean
  /** The latest refusal belongs to this attempt, not to its header node. */
  stopFailure?: string
  stopStatusElement?: HTMLSpanElement
  /** Run once, after the VISUAL freeze has replaced `el`.
   *
   *  The two freezes are separate moments (u7uh.8): the logical one lands on
   *  the authenticated completion and sets `status` above, while the visual
   *  one waits for the backend's block.closed and REPLACES `el`
   *  when it lands (nocx-2v80t.3.27). Between them the block is finished but its element still
   *  reads `cmd-block-running`, and anything written onto that element is
   *  discarded by the replacement.
   *
   *  So a decoration arriving in that window parks here instead of being
   *  applied to an element about to be discarded, or dropped. The
   *  history.recorded receipt is the case that needed it: it raced the
   *  visual freeze and was gone for good — a captured secret with nothing offering to save
   *  it (nocx-ggha). */
  afterVisualFreeze?: () => void
  /** Rows read from the backend's block artifact. They are a paint source,
   *  never a second client-side store of command output. */
  storedRows?: StoredBlockRows
  /** How many of `storedRows` the RUNNING block's body may paint: the rows
   *  whose screen row the painted grid has passed (see
   *  `BlockManager.holdStoredRows`). Undefined on a block that is not
   *  running, which paints all of them — and undefined again the moment the
   *  screen it was taken from is over. */
  storedUpTo?: number
  /** Why the latest read of this block's stored rows failed, when it did
   *  (nocx-2v80t.3.27) — the store could not be asked, or the artifact did
   *  not parse. Set by `markRowsUnreadable`, cleared by the next read that
   *  succeeds. While set, the block says its output could not be read, and
   *  an agent run on it reports this as an error rather than empty output. */
  rowsUnreadable?: string
  /** The authenticated attempt this block is bound to (ADR-0024 §7
   *  projection): set when the running block binds to the published
   *  attempt, kept when the block freezes. Absent only for a block that
   *  never bound (cleared scrollback, never seen running). */
  attemptId?: string
  /** Absolute active-buffer row from the accepted backend frame when the
   *  block was created: the prompt line at app-owned submit, or the cursor
   *  row when a shell-originated attempt's running fact landed. The running
   *  fact binds to the block by its lifetime, never by this row value
   *  (ADR-0024 §5 attachment semantics). */
  startLine: number
  /** Identity and revision of the accepted screen frame that supplied startLine. */
  startAnchor?: BlockScreenAnchor
  /** The absolute buffer line where the block's OUTPUT begins — the first
   *  row serialized at freeze. Differs from `startLine` exactly when the
   *  creation line carries the shell's echo of the command: the app-owned
   *  submit opens the block BEFORE the bytes, and the echo lands on the
   *  creation line, so the output range starts one row later (nocx-4yhi).
   *  The range and the creation time are two different things, and this
   *  is the record of that; a shell-originated block opens after its echo
   *  and defaults to `startLine`. */
  outputStart?: number
  /** The pane's installed-screen generation that supplied `outputStart`
   *  (terminal-content's `_screenGeneration`). The row above is an absolute
   *  row of THAT screen's coordinate, so a hold measured against another one
   *  holds nothing real: a bind installs a fresh screen and a loss ends this
   *  one, and either makes the number stale (nocx-djx1u). */
  outputScreen?: number
  /** The generation the pane reported WITH the anchor; `outputStart` is only
   *  ever stamped from it, so a frame arriving after the screen's life ended
   *  cannot re-place the block in the new screen's row space. */
  outputAnchorScreen?: number
  /** Backend-owned screen anchor; cursor position is never a substitute. */
  outputAnchor?: BlockOutputStart
  /** The block's first output row in the ordered rows stream — the
   *  coordinate a stored row's `from` uses. The body's hold is mapped
   *  through it, so a record whose head is lost or late still stops where
   *  the painted screen stops (nocx-4y82c.1.10). */
  outputStreamStart?: number
  /** Offset from the accepted frame base row when its identity matches the anchor. */
  outputAnchorOffset?: number
  /** Rows of the latest accepted frame above `startLine`, while no output
   *  anchor has placed the block (nocx-zg3k3.32). Nothing clears the
   *  terminal between commands, so until the backend's anchor lands those
   *  rows are the previous command's, and the running block must not show
   *  them. Undefined when the frame is not the buffer the block opened in. */
  startOffset?: number
  /** Absolute active-buffer cursor row from the accepted backend frame when
   *  the block closes. */
  endLine: number
  /** Whether OSC 133 C was received for this command. False when the
   *  block was started from the app-owned submit (nocx-atyf.4). */
  cReceived: boolean
  el: HTMLElement
}

// ── DOM helpers ────────────────────────────────────────────────────────────

function div(className: string, ...children: (string | HTMLElement)[]): HTMLElement {
  const el = document.createElement('div')
  el.className = className
  for (const c of children) {
    if (typeof c === 'string') {
      el.appendChild(document.createTextNode(c))
    } else {
      el.appendChild(c)
    }
  }
  return el
}

/** Whether focus is on nobody at all — no control, no editable surface. The
 *  test a restored running control has to pass before it may take the
 *  keyboard back: a person who focused something else meanwhile keeps it. */
function isNobodyFocused(el: HTMLElement): boolean {
  const active = el.ownerDocument.activeElement
  if (active === null) return true
  if (active === el.ownerDocument.body) return true
  if (active === el.ownerDocument.documentElement) return true
  return active === el
}

// ── Duration ───────────────────────────────────────────────────────────────

/** Below this, `Running · 0.0s` and a finished `0.0s` both read as "took no
 *  time" or "the timer is broken" rather than as an honest measurement
 *  (spec 2026-09-15 §1.7 round 3). It is `_startTicker`'s running-header
 *  threshold: below it there is no duration meta and no separator at all,
 *  which is the absence of a figure rather than a string the formatter could
 *  return. The FIGURES themselves are `formatElapsed`'s (../ui/format-time), one
 *  wording for a running and a finished block — "167m 36s" was the second
 *  wording's own answer to a long run (nocx-ouru5.1.7). */
const DURATION_FLOOR_MS = 100

// ── The header's right-hand group and the block's outcome: one owner ───────

/** THE duration fact, for every kind and both states that show one. The TEXT
 *  is the caller's, and both callers ask the SAME formatter (formatElapsed):
 *  a running block's tenth-second ticks and a finished block's one figure are
 *  one wording (nocx-ouru5.1.7, cf. nocx-hoeq3, spec 2026-09-15 §1.7).
 *  `titleMs`, when given, is the precise figure the tenths display rounds
 *  away — a finished duration's own; a running duration re-derives its
 *  title from the live clock instead (BlockManager._startTicker) and passes
 *  none. `size: 'terminal'` (task A's Meta variant, §3 contract): the body
 *  size, a 20px line box, tabular figures — replacing the 12.25px mono `sm`
 *  the header used before §1.7. The column variance keeps durations in a
 *  tabular column across blocks. */
function durationMeta(text: string, titleMs?: number): HTMLSpanElement {
  const opts: MetaOptions = { tone: 'muted', column: 'duration', size: 'terminal' }
  if (titleMs !== undefined) opts.title = formatExactMs(titleMs)
  return createMeta([text], opts)
}

/**
 * Settle a block: its right-hand group and its `data-outcome`, from the
 * kind's rules, in one place (nocx-hoeq3, nocx-9bpeq.6).
 *
 * Called with the BLOCK, after its header is attached — at build for a block
 * whose outcome was already known, at close for a turn, at replay for a
 * restored command. IDEMPOTENT: the settled facts are cleared first, so a
 * second settle restates the group instead of growing it. The ⋮ is not
 * ours — placeHeaderChip keeps it last, whether or not it exists yet.
 */
export function settleBlockOutcome(
  block: HTMLElement,
  kind: BlockKind,
  durationMs: number | null,
  outcome: BlockOutcome,
  /** Keep the block's FIXED one-line running frame (ADR-3kqrem7v) and settle
   *  only what it SAYS: the spinner, the in-progress word and the signal
   *  controls leave, the outcome's own chips take their place.
   *
   *  This is the LOGICAL freeze's form (ALX-2804). The block still waits for
   *  the backend's `block.closed` there, and until it comes the live region
   *  is still this block's body while the terminal's own fit is reserved
   *  against that 32px header (`controller.runningHeaderHeightPx`). Turning
   *  it into the two-line settled frame at that moment would move every row
   *  below it, unheld, at the completion — the jump `_freezeCard` holds a
   *  reader through — and would do it while the geometry around the grid
   *  still assumes 32px. So the frame stays and the claim goes.
   */
  keepRunningFrame = false,
): void {
  const header = block.querySelector<HTMLElement>(':scope > .cmd-header')
  const right = header?.querySelector<HTMLElement>(':scope > .cmd-header-right')
  if (!header || !right) return
  // The status region no longer spans both text lines once the block has
  // an outcome of its own — settled always aligns with the path line
  // alone (spec 2026-09-15 §1.7). Idempotent, like the rest of this
  // function: a second settle restates `false` rather than needing to
  // check whether it was already set.
  if (!keepRunningFrame) {
    setHeaderInProgress(header, false)
    setCommandBlockFrameVariant(header, undefined)
  }
  for (const stale of right.querySelectorAll(
    // `.ui-meta__sep` is the standalone separator this function places
    // between the word and the duration (spec 2026-09-15 §4) — a second
    // settle must clear it along with the Metas either side, or it doubles.
    // Running signal controls leave together with the running variance;
    // overflow remains the frozen block's normal menu (ADR-3kqrem7v).
    ':scope > .ui-command-block-frame__success, :scope > .ui-meta, :scope > .ui-meta__sep, :scope > .ui-spinner, :scope > .cmd-header-waiting, :scope > [data-control="interrupt"], :scope > [data-control="stop"]',
  )) {
    stale.remove()
  }
  delete block.dataset.outcome
  const rules = blockKindRules(kind).headerRight

  // Each slot the kind declares (in ITS OWN DOM order — `chips` above)
  // becomes an element or nothing at all: a slot that renders nothing must
  // not still cost a separator, which is why the group is built as a list
  // first and joined after, rather than a separator written beside each
  // slot as it is decided. Word before duration (spec 2026-09-15 §4: status
  // word, a muted separator, duration) falls out of `chips`' own order —
  // nothing here hardcodes which slot comes first.
  const chips: Element[] = []
  for (const slot of rules.chips) {
    if (slot === 'duration') {
      if (durationMs !== null) {
        chips.push(durationMeta(formatElapsed(durationMs, elapsedLabels()), durationMs))
      }
      continue
    }
    const spec = rules.terminal(outcome)
    if (!spec) continue
    block.dataset.outcome = spec.outcome
    // The target shows a check beside a successful command duration.
    // Other block kinds retain their own outcome vocabulary.
    if (spec.outcome === 'success') {
      if (kind === 'command') {
        const mark = createCommandSuccess()
        mark.setAttribute('aria-label', t('scrollback.succeeded', 'Succeeded'))
        chips.push(mark)
      }
      continue
    }
    chips.push(
      createMeta([spec.text], {
        tone: spec.outcome === 'failure' ? 'danger' : 'dim',
        size: 'terminal',
      }),
    )
  }
  chips.forEach((chip, i) => {
    if (i > 0 && block.dataset.outcome !== 'success')
      placeHeaderChip(right, createMetaSeparator({ size: 'terminal' }))
    placeHeaderChip(right, chip)
  })
}

/**
 * Create the header row for a block (spec 2026-09-14 §3, geometry amended
 * 2026-09-15 §1.7): a two-line grid — a meta row (where), then the
 * command/question line — with the status region beside the command band
 * for a settled block and spanning both lines, centered, while work is in
 * progress (CommandBlockFrame; `setHeaderInProgress` below decides which).
 * Metadata is text, not chips. A settled block's outcome is NOT decided
 * here: the builder calls settleBlockOutcome once the header is attached,
 * so there is one owner.
 */
function createHeader(
  kind: BlockKind,
  command: string,
  cwd: string,
  location: string,
  status: HeaderStatus,
  store: CommandSnapshotStore,
  author: CommandAuthor = 'shell',
  statusElement?: (element: HTMLSpanElement) => void,
): HTMLElement {
  const {
    header,
    metaRow,
    status: right,
  } = createCommandBlockFrame({
    variant: status === 'running' ? 'running' : undefined,
  })
  const rules = blockKindRules(kind)

  // Who ran it, when it was not the human (design §3.1, nocx-iadtt): the
  // kit's badge in its info tone — the same "informational provenance"
  // register the secret chip speaks. A human's block carries no mark at
  // all; only a non-human author is worth saying out loud. Never a
  // hand-rolled chip: this is the kit's badge, placed like any other chip.
  if (author !== 'shell') {
    const mark = createBadge({ text: author, tone: 'info' })
    mark.dataset.author = author
    metaRow.appendChild(mark)
  }

  // WHERE: the prompt line (spec 2026-09-15 §2) — host (when not this
  // machine, nocx-6w4z), the short path, and the branch once a source
  // reports one (nocx-9bpeq.13 wires that in; `setBlockWhere` below is the
  // seam). The block records what it was BUILT with — cwd and location — so
  // a later `setBlockWhere` can re-render the line in place without asking
  // the caller to keep them around a second time.
  header.dataset.cwd = cwd
  header.dataset.location = location
  const promptFacts: PromptContextFacts = { path: cwdLabel(cwd) }
  if (location) promptFacts.host = location
  metaRow.appendChild(createPromptContext(promptFacts, { presentation: 'history' }))

  if (status === 'running') {
    // The elapsed time, ticking, beside the kit spinner. It used to appear
    // only once the command had finished, which is the one moment you no
    // longer need it — the question "how long has this been going" is asked
    // WHILE it is going. Warp shows it live and so does this (nocx-6w4z).
    //
    // Word, muted separator, duration (spec 2026-09-15 §4) — the same shape
    // a settled block's status word and duration share (settleBlockOutcome
    // below), so the group reads one way whether the block is still going
    // or has already finished. `Running` in the accent tone, matching the
    // ask kind's own in-progress word below (AD-8: one shape for "in
    // progress").
    //
    // NO separator or duration here (spec 2026-09-15 §1.7 round 3): at
    // build time elapsed is always zero, below `DURATION_FLOOR_MS`, and a
    // figure that can only ever read `0.0s` says "took no time" rather than
    // "not yet measured". `BlockManager._startTicker` inserts both, right
    // before Stop/the ⋮, the moment elapsed actually crosses the floor —
    // this header starts, and a block built with no ticker attached stays,
    // bare "Running".
    right.appendChild(
      createSpinner({ label: t('scrollback.chrome.running', 'Running'), size: 'sm' }),
    )
    const word = createMeta([t('scrollback.chrome.running', 'Running')], {
      tone: 'accent',
      size: 'terminal',
    })
    right.appendChild(word)
    statusElement?.(word)
  } else if (status === 'waiting' && rules.statusChips) {
    // The kind's own in-progress vocabulary: the ask block says it is
    // thinking until the first delta lands, and the answer lifecycle removes
    // it at exactly that moment (nocx-ex636). The command kind has no
    // in-progress WORD — its running state is the spinner above — so a
    // command handed this status shows nothing.
    //
    // The SAME spinner a running command's header carries, beside the SAME
    // kind of word (AD-8 — one owner for "this block is in progress", and
    // one shape for it), both inside one placement span so whoever ends the
    // wait removes one thing.
    const waiting = document.createElement('span')
    waiting.className = 'cmd-header-waiting'
    waiting.appendChild(createSpinner({ label: rules.statusChips.inProgress, size: 'sm' }))
    waiting.appendChild(
      createMeta([rules.statusChips.inProgress], { tone: 'accent', size: 'terminal' }),
    )
    right.appendChild(waiting)
  }
  // A settled block's outcome is filled in later, by settleBlockOutcome,
  // once this header is attached to its block — there is no branch here for
  // it, on purpose: there is exactly one place that writes it.

  // The status region spans both text lines, centered, exactly while there
  // is a WORD in progress to show beside the spinner (running, or the ask
  // kind's own waiting vocabulary) — never derived from whether `right`
  // happens to be empty, so an ask block with no statusChips (none exists
  // today, but BLOCK_KIND_RULES allows it) reads as settled from the start
  // rather than centering on an empty box.
  setHeaderInProgress(
    header,
    status === 'running' || (status === 'waiting' && rules.statusChips !== null),
  )

  header.appendChild(metaRow)
  // ── Header text (beside the meta row) ───────────────────────────────
  // The grammar is the kind's (nocx-ex636): a command header carries the
  // same syntactic highlight pass as the live editor (same lexer, same
  // classes — see shell-highlight.ts); a question is prose and renders
  // plain, never through the lexer. The same command markup is painted while
  // running and after the block freezes. The command is known when the call
  // is proposed, so repainting it on return made the first paint read as
  // "the command did not register". The frozen branch uses innerHTML by
  // design, but the pass escapes every byte of the text, so command content
  // can never inject markup.
  const cmdSpan = document.createElement('span')
  cmdSpan.className = 'cmd-header-text'
  if (!rules.highlightHeader) {
    cmdSpan.textContent = command || '(empty)'
  } else {
    const refs = command ? findReferences(command) : []
    if (refs.length > 0) {
      // A vault reference reads as a chip here, exactly as it does in the
      // editor — it is the same fact about the same text, and showing
      // `{{secret:openrouter.ai}}` raw in the block made the block look like
      // a different thing from the line the user typed.
      //
      // Chips and shell highlighting do not compose: the highlighter emits
      // one HTML string for the whole command, and cutting chips into it
      // would mean tokenising the fragments between them, where a quote
      // opened before a reference closes after it. A command carrying a
      // reference therefore renders plain, the way a masked one already does
      // (renderRecordedCommand) — the chip is the emphasis.
      cmdSpan.replaceChildren(commandFragment(command))
    } else {
      if (command) paintShellInto(cmdSpan, command, store)
      else cmdSpan.textContent = t('scrollback.emptyCommand', '(empty)')
    }
    // The terminal-command presentation (spec 2026-09-15 §1.6, task A's
    // ui/shell-command.ts): the shared tokenizer's `.tok-*` spans painted
    // above are the SAME markup the live editor carries; this only scopes
    // how THIS host paints them — `git` in accent, `diff --stat` in body
    // text — rather than the generic `.tok-*` rainbow other consumers (an
    // assistant code fence) keep. Applied once, here, for every command
    // header regardless of which branch above filled it: a masked or
    // reference-bearing command has no `.tok-*` descendants to match, so
    // the identity is inert on that path rather than needing its own guard.
    markShellCommand(cmdSpan)
  }
  // Keep the full displayed command available when the running row truncates.
  // Use rendered text, never raw command bytes that may contain masked secrets.
  cmdSpan.title = cmdSpan.textContent ?? ''
  // The sigil (spec 2026-09-15 §4): the mockup's `›`, as the kit's chevron
  // rather than a text glyph, for the command kind only — ask and tool rows
  // keep the anatomy they already have. It sits BESIDE `.cmd-header-text` in
  // its own row wrapper, never inside it, so the command's own text —
  // copy, selection, `blockCommandText` — reads exactly what it read before.
  if (kind === 'command') {
    const commandRow = div('cmd-header-command')
    const sigil = iconElement(ChevronRightIcon)
    sigil.classList.add('cmd-header-sigil')
    commandRow.appendChild(sigil)
    commandRow.appendChild(cmdSpan)
    header.appendChild(commandRow)
  } else {
    header.appendChild(cmdSpan)
  }

  // The status region is the header's own THIRD grid child, appended last:
  // command-block-frame.css places it by grid-column/row, not by DOM order,
  // so this only has to keep it reachable — never before the command line,
  // since neither it nor the meta row hold anything the button focus order
  // would need to precede (nocx-hoeq3).
  header.appendChild(right)

  return header
}

/**
 * Restate a block's prompt line in place (spec 2026-09-15 §3 seam): once a
 * home or branch source reports one, without asking the caller to keep the
 * block's cwd and location around a second time — the header already carries
 * them, from the moment it was built.
 */
export function setBlockWhere(block: HTMLElement, facts: { home?: string; branch?: string }): void {
  const header = block.querySelector<HTMLElement>(':scope > .cmd-header')
  const promptEl = header?.querySelector<HTMLSpanElement>(
    ':scope > .cmd-header-meta > .ui-prompt-context',
  )
  if (!header || !promptEl) return
  const cwd = header.dataset.cwd ?? ''
  const location = header.dataset.location ?? ''
  const promptFacts: PromptContextFacts = { path: cwdLabel(cwd, facts.home) }
  if (location) promptFacts.host = location
  if (facts.branch) promptFacts.branch = facts.branch
  updatePromptContext(promptEl, promptFacts, { presentation: 'history' })
}

/**
 * A ROW OF A BLOCK'S OUTPUT, in either of the two markups a block is drawn
 * with: the serializer's `.term-line` spans, and `.term-grid-row` — the class
 * a command block's rows carry since the painter cutover (paint-row.ts,
 * nocx-2v80t.3.19, ADR-0009). They never mix inside one block, and they hold
 * the same shape, so every reader of "the rows of this output" asks for both.
 * Spelled once here: a reader that knew only one of the two read a painted
 * block as having no rows at all, which is how a double click on a word of
 * painted output came to select nothing (nocx-zg3k3.15.6).
 */
const OUTPUT_ROW_SELECTOR = '.term-line, .term-grid-row'

/**
 * Returns true when the serialized output HTML is effectively empty.
 */
function isOutputEmpty(html: string): boolean {
  const stripped = html.replace(/<[^>]*>/g, '').replace(/\s/g, '')
  return stripped.length === 0
}

/**
 * A block's output as text, with the line breaks put back.
 *
 * Asked of the BLOCK, because which element holds the output is the
 * block's own fact (nocx-ex636): a command block's output is the
 * `.cmd-output` its builder created, while an answer block's body is
 * appended after the frame — the overflow menu must resolve it from the
 * block at READ time, never hold a builder-time reference that was empty
 * or null. The extraction itself is kind-agnostic: every block's output
 * is `.term-line` rows (an answer body, or a block drawn by the retired
 * serializer) or `.term-grid-row` rows (a command block painted from
 * backend rows, `paint-row.ts`'s own class — nocx-2v80t.3.19) or plain
 * text.
 *
 * Neither row class carries a newline of its own — the line breaks you see
 * are `display: block` in CSS, not characters in the DOM, for either
 * painter — so `outputEl.textContent` returned the whole block as a single
 * run, and "Copy output" pasted a hundred rows of `top` onto one line
 * (nocx-6w4z). The two classes never mix inside one block, but the
 * selector asks for both — never twice, since a node cannot carry two row
 * classes at once — and `querySelectorAll` with a selector list still
 * returns them in DOM order.
 *
 * Falls back to `textContent` when there are no line spans, which is what
 * a block with plain text content would give.
 */
export function blockOutputText(blockEl: HTMLElement | null): string {
  if (!blockEl) return ''
  // A block whose stored rows could not be painted still says WHY on an
  // incomplete notice (paintStoredRows); with no output container that
  // notice IS the output, so the model read and Copy keep seeing it rather
  // than an empty string (nocx-2v80t.3.27's separation, kept by this
  // fallback). The empty-output statement is deliberately not read: a
  // command that printed nothing answers ''.
  const outputEl =
    blockEl.querySelector<HTMLElement>('.cmd-output') ??
    blockEl.querySelector<HTMLElement>('[data-output-incomplete]')
  if (!outputEl) return ''
  // THE CUT'S SENTENCE IS OURS, NOT THE COMMAND'S (nocx-ipuy3). It marks a
  // stretch the store no longer holds, so it is a row of the block as a
  // person reads it and NOT a line the program printed: a copy is the
  // program's output, and storedBlockRowsText — the same read off the model —
  // has no such line either.
  const lines = Array.from(outputEl.querySelectorAll(OUTPUT_ROW_SELECTOR)).filter(
    (line) => !line.classList.contains('cmd-output-gap'),
  )
  if (lines.length === 0) return outputEl.textContent ?? ''
  return lines.map((line) => line.textContent ?? '').join('\n')
}

/** The block's command as text, for a human label naming the block (the
 *  ask chip's value — nocx-x8s2.2). After the history.recorded receipt, the
 *  header renders the MASKED command and data-recorded-command holds the full
 *  stored text: the label reads the same source the block shows (ADR-0021),
 *  never a second derivation of the line. */
export function blockCommandText(blockEl: HTMLElement): string {
  return blockCommandTextOf(blockEl)
}

/** Place a chip in a header's right group, and keep the "⋮" last (nocx-kez4m).
 *
 *  The overflow button is appended when the block is BUILT, so a chip added
 *  by a later lifecycle step — the ask kind's terminal word is the only one
 *  today — lands to its RIGHT unless somebody says otherwise. The owner saw
 *  an answer block reading "⋮ failed" above a command block reading
 *  "50ms ok ⋮" and asked why one row runs backwards.
 *
 *  So the rule lives HERE rather than in each caller: chips go left of the
 *  button, whether or not the button exists yet. A kind added later inherits
 *  the order by using this, instead of learning the button's position by
 *  luck. */
function placeHeaderChip(right: Element, chip: Element): void {
  // `data-block-actions` is the ⋮'s identity alone (nocx-9bpeq.12 round 6):
  // Stop shares the "leave selection and focus-bounce alone" escape hatch
  // through a SEPARATE attribute, `data-block-control` (wireBlockSelection's
  // `mine()`, terminal-content.ts's focus-bounce check), rather than through
  // this one — narrowing every consumer of "which one is the ⋮" to cope with
  // a second element on this attribute was the second-owner defect
  // (AGENTS.md); the identity stays singular instead.
  right.insertBefore(chip, right.querySelector('[data-block-actions]'))
}

/** Fetch the DURABLE text of one answer entry, or null when it is not
 *  stored any more. Injected, never constructed here: this module has no
 *  socket, and the one that does is wired at the composition root. */
export type AnswerTextSource = (entryId: string) => Promise<string | null>

/** What a RUNNING block's ⋮ menu can do about the command in it, beyond
 *  copying its text (nocx-92gfl, nocx-23rph).
 *
 *  Injected, never constructed here, for the same reason `answerText` is:
 *  this module owns block DOM and holds neither an editor nor a socket. Both
 *  entries also exist as a keystroke — ⌘/Ctrl+Enter summons, Ctrl+C
 *  interrupts — and the menu is deliberately a SECOND DOOR to the same
 *  handlers rather than a second implementation: a gesture nobody can see is
 *  a gesture nobody uses, and two implementations of one action are two
 *  behaviours waiting to diverge. */
export interface RunningBlockActions {
  /** Stop a live command through the backend's escalation ladder. */
  stop(): void
  /** Interrupt is distinct from Stop. Absent for non-command embeddings. */
  interrupt?(): void
  /** Return chrome focus to the existing terminal input (ADR-3kqrem7v). */
  returnToGrid?(): void
  /** Whether time-limited actions still belong to this specific block. */
  isActive(blockEl: HTMLElement): boolean
  /** Whether this block is currently granted to the next question. */
  isGranted?(blockEl: HTMLElement): boolean
  /** Whether grants can be offered for the active input target right now. */
  grantsAvailable?(): boolean
  /** Toggle this whole block's grant, independent of liveness. */
  toggleGrant?(blockEl: HTMLElement): void
}

const overflowMenuClosers = new WeakMap<HTMLElement, () => void>()

/** Each block's menu, reachable at a point — the pane's right-click door
 *  (nocx-a9x6u). Registered where the ⋮ and the rows are built, so the two
 *  doors can never name two lists. */
const blockMenuOpeners = new WeakMap<HTMLElement, (x: number, y: number) => void>()

/**
 * Build the block's "⋮" (nocx-9bpeq.5): a kit IconButton whose click mounts
 * the kit ContextMenu as a render island — created on open, disposed on
 * close — rather than the hand-rolled position:fixed dropdown this once was.
 * The menu itself positions and dismisses itself (ContextMenu's own anchor,
 * clamp and outside-click/Escape handling); this function only decides which
 * items apply to this block (copy, wrap, grant, stop, show dump) and reopens
 * them fresh on every open, since a running block's actions change block to
 * block.
 */
function buildOverflowMenu(
  blockEl: HTMLElement,
  command: string,
  answerText?: AnswerTextSource,
  running?: RunningBlockActions,
): HTMLElement {
  /** Disposes the open menu's Solid root, or null while closed. The menu is a
   *  render island: mounted on open, disposed on close (spec 2026-09-14 §6.3). */
  let dispose: (() => void) | null = null

  const closeMenu = (): void => {
    const d = dispose
    dispose = null
    d?.()
  }

  const btn = createIconButton({
    size: blockEl.classList.contains('cmd-block-running') ? 'sm' : 'xs',
    ariaLabel: t('scrollback.chrome.blockActions', 'Block actions'),
    icon: () => iconElement(MoreIcon),
    // `data-block-actions` is the ⋮'s OWN identity — the one element every
    // "find the block-actions button" caller (placeHeaderChip here, a dozen
    // e2e specs, restored-block.test.ts, turn-children.test.ts) may assume
    // it uniquely names. `data-block-control` is the SEPARATE, shared
    // "leave selection and focus-bounce alone" attribute the Stop control
    // also carries (nocx-9bpeq.12 round 6) — the ⋮ needs it too, since it is
    // itself a control inside the header those two mechanisms must not
    // touch.
    attrs: { 'data-block-actions': '', 'data-block-control': '' },
    onClick: (e) => {
      e.stopPropagation()
      e.preventDefault()
      if (dispose !== null) {
        closeMenu()
        return
      }
      openMenu()
    },
  })

  overflowMenuClosers.set(blockEl, closeMenu)
  const onBlockSettled = (): void => {
    closeMenu()
    blockEl.removeEventListener('nocx:block-settled', onBlockSettled)
  }
  blockEl.addEventListener('nocx:block-settled', onBlockSettled)

  // WHERE A BLOCK'S OUTPUT COMES FROM, AND WHY THE TWO KINDS DIFFER (nocx-v13pd).
  // A COMMAND block copies what the terminal DREW: the rows in the DOM are the
  // artefact. An ANSWER block copies what was RECORDED: the DOM is a rendering of
  // the markdown, so a copy scraped from it would quietly differ from what the
  // model said. Copying an answer is therefore async — the item reports the work
  // (busyLabel) — and a fetch that comes back empty REFUSES rather than falling
  // back to the painted text.
  const isAnswer = (): boolean => blockEl.dataset.blockKind === 'ask'

  const storedAnswer = async (): Promise<string | null> => {
    const entryId = blockEl.dataset.entryId
    if (!entryId || !answerText) return null
    return answerText(entryId)
  }

  const refuseCopy = (): void => {
    showToast({
      level: 'warning',
      message: t(
        'scrollback.chrome.copyRefused',
        'The stored answer is not available, so nothing was copied.',
      ),
    })
  }

  /** The command as the block shows it: once history.recorded arrives, the
   *  MASKED command in data-recorded-command (ADR-0021). */
  const intent = (): string => blockEl.getAttribute('data-recorded-command') ?? command

  // The label names the EFFECTIVE wrap state: the attribute answers when it is
  // there, and the rendered style answers when the setting decided (see the
  // history of this item in git for the full argument).
  const wrapOn = (): boolean => {
    const attr = blockEl.getAttribute('data-wrap')
    if (attr === 'on') return true
    if (attr === 'off') return false
    const out = blockEl.querySelector<HTMLElement>('.cmd-output')
    return out ? getComputedStyle(out).whiteSpace.startsWith('pre-wrap') : false
  }

  function items(): ContextMenuItem[] {
    const list: ContextMenuItem[] = []
    if (running?.toggleGrant && (running.grantsAvailable?.() ?? true)) {
      list.push({
        id: 'grant',
        label: running.isGranted?.(blockEl)
          ? t('scrollback.unmark', 'Unmark')
          : t('scrollback.askAboutBlock', 'Ask about this block'),
        icon: PinIcon,
        onSelect: () => running.toggleGrant?.(blockEl),
      })
    }
    // Stopping is the only liveness-bound action; granting is not.
    if (running && running.isActive(blockEl)) {
      list.push({
        id: 'stop',
        label: t('scrollback.chrome.stop', 'Stop'),
        icon: SquareIcon,
        onSelect: () => {
          if (running.isActive(blockEl)) running.stop()
        },
      })
    }
    list.push({
      id: 'copy-command',
      label: t('scrollback.chrome.copyCommand', 'Copy command'),
      icon: CopyIcon,
      onSelect: () => clipboardFallback(intent()),
    })
    if (isAnswer()) {
      list.push(
        {
          id: 'copy-output',
          label: t('scrollback.chrome.copyOutput', 'Copy output'),
          icon: CopyIcon,
          busyLabel: t('scrollback.chrome.copying', 'Copying…'),
          onSelect: async () => {
            const stored = await storedAnswer()
            if (stored === null) refuseCopy()
            else clipboardFallback(stored)
          },
        },
        {
          id: 'copy-all',
          label: t('scrollback.chrome.copyAll', 'Copy all'),
          icon: CopyIcon,
          busyLabel: t('scrollback.chrome.copying', 'Copying…'),
          // The same source as Copy output, deliberately: two items on one block
          // reading one thing from two places is how they start to disagree.
          onSelect: async () => {
            const stored = await storedAnswer()
            if (stored === null) refuseCopy()
            else clipboardFallback(`${intent()}\n${stored}`)
          },
        },
      )
    } else {
      // The DOM body is the only command-output source. It is painted from
      // backend rows and never reconstructed from the terminal input buffer.
      const outputAsText = (): string => blockOutputText(blockEl)
      list.push(
        {
          id: 'copy-output',
          label: t('scrollback.chrome.copyOutput', 'Copy output'),
          icon: CopyIcon,
          onSelect: () => clipboardFallback(outputAsText()),
        },
        {
          id: 'copy-all',
          label: t('scrollback.chrome.copyAll', 'Copy all'),
          icon: CopyIcon,
          onSelect: () => clipboardFallback(`${intent()}\n${outputAsText()}`),
        },
      )
    }
    list.push({
      id: 'wrap',
      label: wrapOn()
        ? t('scrollback.doNotWrap', 'Do not wrap')
        : t('scrollback.wrapLines', 'Wrap lines'),
      icon: ArrowDownUpIcon,
      onSelect: () => blockEl.setAttribute('data-wrap', wrapOn() ? 'off' : 'on'),
    })
    return list
  }

  /** Show this block's menu at a point in viewport pixels.
   *
   *  TWO DOORS, ONE MENU (nocx-a9x6u). The ⋮ opens it hanging from its own
   *  right edge (`align: 'end'`); a right-click on the block opens it AT THE
   *  POINTER (`align: 'start'`, no anchor). Both reach `items()` above, the
   *  one place the rows are decided — a second list built for the pointer
   *  would agree with this one everywhere anyone looked and disagree about
   *  Stop or the grant the first time a block was running.
   *
   *  Re-opened rather than toggled: a second right-click is a new question
   *  about a new place, not a request to put the first answer away. */
  function showMenu(point: {
    x: number
    y: number
    align: 'start' | 'end'
    anchor?: HTMLElement
  }): void {
    closeMenu()
    const host = document.createElement('div')
    dispose = render(
      () =>
        createComponent(ContextMenu, {
          open: true,
          align: point.align,
          anchor: point.anchor,
          x: point.x,
          y: point.y,
          items: items(),
          onClose: closeMenu,
          'data-testid': 'block-actions-menu',
        }),
      host,
    )
  }

  function openMenu(): void {
    // Right-aligned to the button, below it: the kit turns `align: 'end'` into
    // `x - width` and clamps through menu-geometry.ts (nocx-vnirv.2).
    const rect = btn.getBoundingClientRect()
    showMenu({ x: rect.right, y: rect.bottom + 2, align: 'end', anchor: btn })
  }

  // The block's own menu, openable from outside this closure: the pane's
  // right-click handler asks the BLOCK which rows it offers rather than
  // deciding any itself (nocx-a9x6u).
  blockMenuOpeners.set(blockEl, (x, y) => showMenu({ x, y, align: 'start' }))

  return btn
}

/** The block's menu at a point, for the gesture the block itself does not
 *  receive — a right-click handled by the pane. Answers whether the block has
 *  a menu at all: a kind with no header draws no ⋮ (BlockKind.noHeader), and
 *  a right-click there does nothing of its own. */
export function openBlockMenuAt(blockEl: HTMLElement, x: number, y: number): boolean {
  const open = blockMenuOpeners.get(blockEl)
  if (open === undefined) return false
  open(x, y)
  return true
}

// ── Selection helpers ──────────────────────────────────────────────────────

const SELECTED_CLASS = 'cmd-block-selected'

/**
 * Get the currently selected block's DOM element, if any.
 */
export function getSelectedBlock(container: HTMLElement): HTMLElement | null {
  return container.querySelector(`.${SELECTED_CLASS}`)
}

/**
 * Deselect all blocks inside the container. Returns true if a block was deselected.
 */
export function deselectAllBlocks(container: HTMLElement): boolean {
  const sel = getSelectedBlock(container)
  if (sel) {
    sel.classList.remove(SELECTED_CLASS)
    return true
  }
  return false
}

/**
 * Wire full-block click-to-select (P1-7).
 * Click (mousedown+up without significant movement) selects the block.
 * Drag (mousedown+move) starts text selection and does NOT select the block.
 * @param onSelect callback(id, selected) — notifies the manager of selection changes.
 *
 * THE INNERMOST BLOCK OWNS THE CLICK (ADR-0040). A turn CONTAINS the blocks
 * it caused now, so a click inside a child bubbles through the parent's
 * listener too, and both would claim it — two surfaces owning one input,
 * which AGENTS.md forbids whichever one wins by evaluation order. The nearest
 * `.cmd-block` ancestor of the target is the one that was clicked; every
 * other listener on the way up stands down.
 */
function wireBlockSelection(
  blockEl: HTMLElement,
  container: HTMLElement,
  blockId: number,
  onSelect: (id: number, selected: boolean) => void,
): void {
  let mouseMoved = false

  /** This block is the one the pointer is actually in — not an ancestor of
   *  it, and not a control the header carries (the ⋮, the running Stop
   *  button) or its menu, which own their own clicks. `data-block-control`
   *  is the shared attribute every such control carries (nocx-9bpeq.12
   *  round 6) — never `data-block-actions`, which is the ⋮'s own identity
   *  and, since round 4, no longer unique to it alone. */
  const mine = (e: Event): boolean => {
    const target = e.target as HTMLElement
    if (target.closest('[data-block-control], .ui-context-menu')) return false
    // THE GRID'S OWN PRESS IS THE GRID'S (ADR-3kqrem7v). The live region is this
    // block's body while the command runs, and a press in it reaches this
    // listener — but the row under the pointer is the painter's, and the
    // grid's own gesture (painter/selection-gesture.ts) is the one owner of
    // it. This block's click-to-select claimed that press instead, so the
    // block-selection keyboard branch ate the next character typed into the
    // running program (measured, e2e/live-to-card-joined.spec.ts) and the
    // Escape that should have stopped a streaming answer deselected the block
    // (e2e/ask-about-a-running-command.spec.ts). One press, one owner: the
    // block owns its header and its own rows, never the terminal's.
    if (insideLiveRegion(e.target)) return false
    return target.closest('.cmd-block') === blockEl
  }

  blockEl.addEventListener('mousedown', (e) => {
    if (!mine(e)) return
    mouseMoved = false
  })

  blockEl.addEventListener('mousemove', () => {
    mouseMoved = true
  })

  blockEl.addEventListener('mouseup', (e) => {
    if (!mine(e)) return
    if (mouseMoved) return
    // A RELEASE THAT ENDS A DOUBLE CLICK IS NOT A CLICK (nocx-zg3k3.15.6).
    // `detail` is the browser's own count of the clicks a release closes: 2
    // and above is a double or triple click, whose second press the block's
    // word rule owns and whose third the painter's row rule owns. Toggling the
    // block's own selection here answered both of them over the word the
    // person had just selected. A keyboard activation reports detail 0 and is
    // still a click.
    if (e.detail >= 2) return

    // Toggle selection: if already selected, deselect; otherwise select
    const currentlySelected = blockEl.classList.contains(SELECTED_CLASS)
    if (currentlySelected) {
      blockEl.classList.remove(SELECTED_CLASS)
      onSelect(blockId, false)
    } else {
      // Deselect others first (single-select P1-8)
      const prev = getSelectedBlock(container)
      if (prev) prev.classList.remove(SELECTED_CLASS)
      blockEl.classList.add(SELECTED_CLASS)
      onSelect(blockId, true)
    }
    mouseMoved = false
  })
}

// ── Block builders ─────────────────────────────────────────────────────────

/** Give the block tree a named, keyboard-reachable structure. The block
 *  owns its group name; its header text remains the content name, and nested
 *  blocks remain separate groups in DOM order. */
function setBlockAccessibility(wrapper: HTMLElement, kind: BlockKind): void {
  const label = wrapper.querySelector<HTMLElement>('.cmd-header-text')?.textContent?.trim()
  wrapper.setAttribute('role', 'group')
  wrapper.tabIndex = 0
  wrapper.setAttribute(
    'aria-label',
    label
      ? t('scrollback.block.aria.named', '{kind} block: {label}', { kind, label })
      : t('scrollback.block.aria', '{kind} block', { kind }),
  )
}

/**
 * Create a frozen command block DOM element with header + serialized output.
 * `status` 'entered' (N6) is the block the ssh command froze into when the
 * remote session began: painted as neither success nor failure, no exit code.
 * The block DECLARES its kind (nocx-ex636); the rendering rules —
 * highlighting, wrapping, the status vocabulary — are read from it.
 */
export function createCommandBlock(
  kind: BlockKind,
  id: number,
  command: string,
  cwd: string,
  location: string,
  outputHtml: string,
  durationMs: number | null,
  exitCode: number | null,
  status: BuiltStatus,
  getContainer: () => HTMLElement,
  onSelect: (id: number, selected: boolean) => void,
  store: CommandSnapshotStore,
  // REQUIRED, and deliberately not defaulted (nocx-4em1z). Who wrote a
  // block is a fact every caller holds and none may shrug off: the restore
  // path defaulted it by omission and every restored tab forgot that the
  // assistant had run the command. This is the shape that hid the close
  // wrapper's dropped model too — an arity the type system was happy to
  // accept. A call site that forgets it must not compile.
  author: CommandAuthor,
  answerText?: AnswerTextSource,
  menuActions?: RunningBlockActions,
  /** Durable ledger identity, when this block already has one. Renderer
   *  selection ids remain internal and never cross this DOM seam. */
  entryId?: string,
  /** Command output is painted later from backend-owned stored rows. */
): HTMLElement {
  const wrapper = document.createElement('div')
  wrapper.className = 'cmd-block'
  // The block declares its kind once, in the DOM a person's tools can see:
  // the flow can tell a question from a command without reading the text
  // (nocx-ex636).
  wrapper.dataset.blockKind = kind
  const rules = blockKindRules(kind)
  // The entered block's own visual state (N6): frozen on environment entry,
  // neither success nor failure. The hook a stylesheet styles; the header
  // itself already refuses to paint an exit code or a failure for it.
  if (status === 'entered') wrapper.classList.add('cmd-block-entered')
  // The third state's hook, and the reason it is a class rather than a chip:
  // a chip states an outcome, and this block has none — what it has is a
  // reason, which the pane's notice says once for all of them rather than
  // repeating on every header (nocx-k6p18.5).
  if (status === 'unreconciled') wrapper.classList.add('cmd-block-unreconciled')
  // A command carrying a vault reference renders its references as chips,
  // so the header's own text no longer spells the command. Copy reads the
  // full text from here — the reference intact, which is what the user
  // typed, what the store keeps, and what pastes usefully onto another
  // machine. renderRecordedCommand overwrites it with the masked text when
  // the ack lands, which is the same rule one step later.
  if (command && findReferences(command).length > 0) wrapper.dataset.recordedCommand = command
  if (entryId) wrapper.dataset.entryId = entryId

  let outputEl: HTMLElement | null = null
  if (outputHtml && !isOutputEmpty(outputHtml)) {
    if (!rules.outputClass) {
      // A kind that declares no body may not be given one. Loud, like
      // blockKindRules itself: silently choosing a class here would give the
      // block a wrap policy nobody declared for it (nocx-ex636).
      throw new Error(`block kind ${kind} has no body, but output was given`)
    }
    outputEl = document.createElement('div')
    outputEl.className = rules.outputClass
    outputEl.innerHTML = outputHtml
    // Paths and urls become clickable HERE, once, at freeze — the rows are
    // fixed from this moment and never re-serialized, so a pass per block
    // beats a pass per click. The gesture itself is attached once per tab
    // (terminal-links/surface.ts); this only puts the elements in reach of
    // it. The grammar is shared with the live terminal grid rather than
    // spelled twice — see terminal-links/detect.ts for why that matters.
    decorateLinks(outputEl)
  }

  // A kind that draws no header draws no ⋮ either — the button lives in the
  // header — and a run of prose is the one that does not (ADR-0040): there
  // is nothing to name it, because the intent was the question.
  if (rules.header) {
    const header = createHeader(kind, command, cwd, location, status, store, author)
    // THE TURN'S WAY OUT (nocx-hf6ll). A question being answered is work in
    // progress exactly as a command is, and its header carries the same `□`
    // Stop in the same place — before the ⋮, where a running command's sits.
    // Ungated (`gate: false`): the block's own lifetime is what says the turn
    // runs, and the ask surface's stop() is the one owner that reserves a
    // pre-ack cancellation and refuses a repeat in silence.
    if (kind === 'ask' && status === 'waiting' && menuActions) {
      header
        .querySelector('.cmd-header-right')
        ?.appendChild(createStopControl(menuActions, wrapper, false))
    }
    // Overflow menu (P2-9) — always the LAST element of the header-right
    // group (owner directive: ⋮ never shifts position). It reads the block's
    // copyable text from the BLOCK, at click time (nocx-ex636).
    if (kind !== 'tool') {
      const overflow = buildOverflowMenu(wrapper, command, answerText, menuActions)
      header.querySelector('.cmd-header-right')?.appendChild(overflow)
    }
    wrapper.appendChild(header)
    // Settle the block's outcome now that its header is attached — there is
    // one owner for this (nocx-hoeq3, nocx-9bpeq.6). A block still WAITING
    // has no outcome to settle yet; its header already drew the in-progress
    // state above, and settling here would strip it right back off.
    if (status !== 'waiting') {
      settleBlockOutcome(wrapper, kind, durationMs, { status, exitCode })
    }
  }
  if (outputEl) wrapper.appendChild(outputEl)

  // Full-block click-to-select with drag distinction (P1-7, P1-8).
  setBlockAccessibility(wrapper, kind)
  wireBlockSelection(wrapper, getContainer(), id, onSelect)

  // Double-click selects a whole token the way xterm does it (nocx-w7h.11,
  // spec v9 §2): xterm's SelectionService.handleMouseDown calls
  // preventDefault() FIRST — "Tell the browser not to start a regular
  // selection" — and only then branches on event.detail, computing the word
  // bounds from its own model and applying the selection once. The frozen
  // block mirrors that ordering. The browser's native word selection would
  // otherwise be created on the SECOND MOUSEDOWN (event.detail === 2),
  // before the dblclick event fires — observed by copy-on-select on mouseup
  // and copied, one word, before any later expansion could run. Intercepting
  // the mousedown means exactly one selection state exists, already correct,
  // and there is no race to order. A single mousedown (detail 1) is not
  // intercepted: drag selection and click-to-select keep working.
  wrapper.addEventListener('mousedown', (e: MouseEvent) => {
    // `data-block-control` (nocx-9bpeq.12 round 6) — the shared attribute a
    // header control carries, not `data-block-actions`, the ⋮'s own
    // identity alone. See wireBlockSelection's `mine()` for the same guard.
    if ((e.target as HTMLElement).closest('[data-block-control], .ui-context-menu')) return
    // The innermost block owns the gesture, for the reason selection does:
    // a turn contains the blocks it caused, so the same double-click reaches
    // every ancestor's listener (ADR-0040).
    if ((e.target as HTMLElement).closest('.cmd-block') !== wrapper) return
    // THE GRID'S OWN ROWS ARE THE GRID'S (ADR-3kqrem7v). The live region is this
    // block's body while the command runs, so a double click on one of its
    // rows reaches this listener — and this rule is not the one that owns it.
    // It reads the row's TEXT NODES, which in painted output are runs of
    // cells, so it would cut the token at the run the pointer sat in
    // (measured: `dbl` copied where the word was `~/dbl-mvf8dc0n.txt`,
    // e2e/clipboard.spec.ts). The painter's own double click
    // (painter/selection-gesture.ts) reads the CELL SNAPSHOT, where a token is
    // a run of cells — one rule, and it is the one the live grid has always
    // had. This block stands down HERE, before its preventDefault: that is
    // exactly what it did while the region sat outside every block, and the
    // gesture a person makes is the same gesture.
    if (insideLiveRegion(e.target)) return
    if (e.detail !== 2) return
    e.preventDefault()
    // THE ROW THE POINTER IS IN, by the same two markups the copy reader
    // reads (OUTPUT_ROW_SELECTOR above) plus the header's own text — a header
    // word is a word for this gesture too. Naming only `.term-line` here left
    // a PAINTED block's rows unrecognised, and since this handler has already
    // cancelled the native word selection by then, the gesture selected
    // nothing at all (nocx-zg3k3.15.6).
    const caret = document.caretRangeFromPoint?.(e.clientX, e.clientY)
    if (!caret || caret.startContainer.nodeType !== Node.TEXT_NODE) return
    const line = caret.startContainer.parentElement?.closest<HTMLElement>(
      `${OUTPUT_ROW_SELECTOR}, .cmd-header-text`,
    )
    if (!line) return
    const range = wordRangeIn(line, caret.startContainer as Text, caret.startOffset)
    if (!range) return
    const sel = window.getSelection()
    if (!sel) return
    // AND THE WORD IS THE WHOLE OF THE GESTURE (nocx-zg3k3.15.6). Only at the
    // second press does the browser say the pair is a pair (detail 2), and by
    // then the pair's FIRST release has already run the block's own
    // click-to-select (P1-7) and painted the whole block. A double click means
    // the word under the pointer, so that highlight is taken back here rather
    // than left standing beside it, and the pair's second release stands down
    // in wireBlockSelection — the release that used to toggle it off again.
    // Two surfaces answered one sequence, and the person saw the block light
    // up and the selection go (AGENTS.md, one owner per input).
    if (wrapper.classList.contains(SELECTED_CLASS)) {
      wrapper.classList.remove(SELECTED_CLASS)
      onSelect(id, false)
    }
    sel.removeAllRanges()
    sel.addRange(range)
  })

  return wrapper
}

/**
 * ONE stand-in for "work is happening here and nothing has been written
 * yet" (nocx-vnirv.1): three dots where the first output line will land.
 * The same markup stands in a TURN's children while the model thinks or a
 * tool runs, and inside the LIVE REGION while a command runs — one class,
 * one builder, one owner (AD-8). A second indicator that merely looked
 * alike would be two owners of one fact, free to drift apart.
 *
 * `ariaLabel` is the caller's word for the work: the ask kind says
 * "thinking" (its statusChips vocabulary); a command has no in-progress
 * word of its own — its header reports with the spinner — so the
 * command's stand-in carries none.
 */
function createWorkingIndicator(ariaLabel?: string): HTMLElement {
  const typing = document.createElement('span')
  typing.className = 'cmd-answer-typing'
  if (ariaLabel) typing.setAttribute('aria-label', ariaLabel)
  for (let i = 0; i < 3; i++) typing.appendChild(document.createElement('i'))
  return typing
}

/**
 * The `□` Stop a running header carries — ONE control for the two kinds of
 * header that run (a command and a turn being answered), built from the kit's
 * IconButton and placed by whoever owns that header.
 *
 * `gate` says whether the control re-checks that its block is still live at
 * the click. A COMMAND's header keeps its nodes when the block is parked or
 * displaced (ALX-2804), so it must — otherwise a button nobody can act on goes
 * on advertising. A TURN's header is the turn: its Stop exists only while the
 * turn does (`settleBlockOutcome` removes it), and gating it on the ask
 * surface's own liveness heuristic dropped the click in the pre-ack window —
 * the person saw a Stop, pressed it, and nothing happened.
 */
function createStopControl(
  running: RunningBlockActions,
  blockEl: HTMLElement,
  gate: boolean,
): HTMLButtonElement {
  return createIconButton({
    size: 'sm',
    tone: 'danger',
    ariaLabel: t('scrollback.chrome.stop', 'Stop'),
    title: t('scrollback.chrome.stop', 'Stop'),
    icon: () => iconElement(SquareIcon),
    attrs: { 'data-block-control': 'stop', 'data-control': 'stop' },
    onClick: (e) => {
      e.stopPropagation()
      if (!gate || running.isActive(blockEl)) running.stop()
    },
  })
}

/**
 * Create a "running" block element — shows a spinner, no output area.
 */
export function createRunningBlock(
  id: number,
  command: string,
  cwd: string,
  location: string,
  getContainer: () => HTMLElement,
  onSelect: (id: number, selected: boolean) => void,
  store: CommandSnapshotStore,
  author: CommandAuthor = 'shell',
  /** What this block's ⋮ menu can do about the command while it runs. Absent
   *  in a bare-bones embedding, and then the menu is exactly what it was. */
  running?: RunningBlockActions,
  statusElement?: (element: HTMLSpanElement) => void,
): HTMLElement {
  const wrapper = document.createElement('div')
  wrapper.className = 'cmd-block cmd-block-running'
  // A running block is a command in flight; it declares the command kind
  // like the block it will freeze into (nocx-ex636).
  wrapper.dataset.blockKind = 'command'
  if (command && findReferences(command).length > 0) wrapper.dataset.recordedCommand = command

  const header = createHeader(
    'command',
    command,
    cwd,
    location,
    'running',
    store,
    author,
    statusElement,
  )
  const right = header.querySelector('.cmd-header-right')

  // ADR-3kqrem7v: native, always-visible controls in the same header node.
  // Build before assignment of runningBlock; gate actions at activation time.
  if (right && running) {
    if (running.interrupt) {
      const interrupt = createIconButton({
        size: 'sm',
        ariaLabel: t('scrollback.chrome.interrupt', 'Interrupt'),
        title: t(
          'scrollback.chrome.interruptTitle',
          'Interrupt (Ctrl+C) — focus controls: Alt+F10',
        ),
        icon: () => iconElement(PauseIcon),
        attrs: { 'data-block-control': 'interrupt', 'data-control': 'interrupt' },
        onClick: (e) => {
          e.stopPropagation()
          if (!running.isActive(wrapper)) return
          running.interrupt?.()
          if (running.isActive(wrapper)) running.returnToGrid?.()
        },
      })
      interrupt.setAttribute('aria-keyshortcuts', 'Alt+F10')
      right.appendChild(interrupt)
    }
    right.appendChild(createStopControl(running, wrapper, true))

    // Only the running header owns these keys. Inner Tab/Shift+Tab and
    // button activation remain native; program Tab never reaches this node.
    header.addEventListener('keydown', (e) => {
      if (header.dataset.variant !== 'running' || !running.returnToGrid) return
      const target = e.target
      if (!(target instanceof HTMLButtonElement) || !target.hasAttribute('data-block-control'))
        return
      const controls = [
        ...header.querySelectorAll<HTMLButtonElement>('button[data-block-control]'),
      ].filter((button) => !button.disabled && button.tabIndex >= 0)
      const boundary =
        e.key === 'Tab' &&
        !e.altKey &&
        !e.ctrlKey &&
        !e.metaKey &&
        (e.shiftKey ? target === controls[0] : target === controls[controls.length - 1])
      if (e.key !== 'Escape' && !boundary) return
      e.preventDefault()
      e.stopPropagation()
      running.returnToGrid()
    })
  }

  // Overflow menu — copying the command, plus what can be done ABOUT the
  // command while it is still running (nocx-92gfl, nocx-23rph).
  // Always the LAST element of header-right (owner directive).
  const overflow = buildOverflowMenu(wrapper, command, undefined, running)
  if (right) right.appendChild(overflow)

  wrapper.appendChild(header)
  setBlockAccessibility(wrapper, 'command')
  wireBlockSelection(wrapper, getContainer(), id, onSelect)

  return wrapper
}

/**
 * Freeze a running block: replace it with a frozen version.
 *
 * `status` is the presentation, never derived from the exit code alone:
 * 'entered' (N6) freezes on environment entry — neither success nor
 * failure, no exit code — and the old exitCode === null → 'failure' mapping
 * is exactly the bug this must not inherit. 'cancelled' (nocx-9bpeq.19) is
 * the other exception: a nonzero exit the caller already knows was caused
 * by a stop request through nocx, never derived here either. The D path
 * passes 'success'/'failure'/'cancelled' from `freezeFromAttempt`'s own
 * derivation; entry passes 'entered' with a null code.
 */
export function freezeBlock(
  el: HTMLElement,
  id: number,
  command: string,
  cwd: string,
  location: string,
  outputHtml: string,
  durationMs: number,
  exitCode: number | null,
  getContainer: () => HTMLElement,
  onSelect: (id: number, selected: boolean) => void,
  store: CommandSnapshotStore,
  status: 'success' | 'failure' | 'cancelled' | 'entered' | 'unknown',
  author: CommandAuthor = 'shell',
  menuActions?: RunningBlockActions,
  entryId?: string,
  /** Runs on the frozen element while it is BUILT and still OFF the document,
   *  before it replaces the running one (nocx-3wmve). The one caller paints
   *  the rows the block already shows into it, so the transcript never has a
   *  frame — nor a layout — where the body of the block being read is gone. */
  beforeSwap?: (el: HTMLElement) => void,
): HTMLElement {
  const newEl = createCommandBlock(
    'command',
    id,
    command,
    cwd,
    location,
    outputHtml,
    durationMs,
    exitCode,
    status,
    getContainer,
    onSelect,
    store,
    author,
    undefined,
    menuActions,
    entryId,
  )
  beforeSwap?.(newEl)
  if (el.parentNode) {
    el.parentNode.replaceChild(newEl, el)
  }

  return newEl
}

/**
 * Re-render a frozen block's command line once history.recorded arrives: the
 * MASKED command with an unresolved chip at every redaction span — what you
 * see in the block is what went to the store, and the receipt has something
 * to point at when a row is hovered. The chips carry their redaction span
 * (data-redaction-start/end) so the receipt's hover can emphasise exactly one.
 *
 * Copying the block copies the MASKED text: the full masked command lives
 * in data-recorded-command (the chips in the header are labels, never the
 * stored text), and the overflow menu prefers it over the pre-receipt line.
 * This is the round's named trade — after the receipt the renderer no longer
 * holds the plaintext for this block, and neither does the clipboard.
 */
export function renderRecordedCommand(
  blockEl: HTMLElement,
  maskedCommand: string,
  redactions: ReadonlyArray<{ kind: SecretKind; start: number; end: number }>,
): void {
  blockEl.dataset.recordedCommand = maskedCommand
  const headerText = blockEl.querySelector<HTMLElement>('.cmd-header-text')
  if (!headerText) return
  // The segments are plain text (no shell highlighting): a mask breaks the
  // token the highlighter would colour anyway, and the chips are the
  // emphasis now. Offsets are UTF-16 units into maskedCommand, clamped so
  const frag = document.createDocumentFragment()
  let pos = 0
  redactions.forEach((r, i) => {
    const from = Math.max(pos, Math.min(r.start, maskedCommand.length))
    const to = Math.max(from, Math.min(r.end, maskedCommand.length))
    if (from > pos) frag.appendChild(document.createTextNode(maskedCommand.slice(pos, from)))
    if (to > from) {
      const chip = createSecretChipUnresolved(KIND_LABELS[r.kind], secretChipTitles())
      chip.dataset.redactionIndex = String(i)
      chip.dataset.redactionStart = String(r.start)
      chip.dataset.redactionEnd = String(r.end)
      frag.appendChild(chip)
    }
    pos = to
  })
  if (pos < maskedCommand.length) {
    frag.appendChild(document.createTextNode(maskedCommand.slice(pos)))
  }
  headerText.replaceChildren(frag)
}

// ── Block manager ──────────────────────────────────────────────────────────

export interface BlockManagerOpts {
  now?: () => number
  /** The tab's command-existence snapshot store (OSC 636), passed through to
   *  every frozen header this manager creates. */
  snapshotStore: CommandSnapshotStore
  /** Fired when a DEFERRED freeze lands — the backend's block.closed met a
   *  completion that was waiting for it. The freeze originated inside the
   *  manager (`blockClosed`), so the caller learns to settle around this
   *  exact frozen record. */
  onDeferredFreeze?: (rec: BlockRecord) => void
  /** Fired at the end of EVERY visual freeze — the moment the frozen
   *  element replaces the running one and the block's output rows are fixed
   *  in the DOM (nocx-tjppv: the run tool's completion wait reads the
   *  output window from the frozen block, so it must observe this exact
   *  moment, not the logical freeze, which may still be waiting on the
   *  backend's block.closed). Fires after afterVisualFreeze, so a waiter that sets
   *  that slot and an observer here never race. */
  onBlockFrozen?: (rec: BlockRecord) => void
  /** Fired with the elements this manager actually removed from the DOM
   *  (clearAll, an erase boundary). The caller's entry-id index drops those
   *  elements; an index that outlives them keeps their rows alive. */
  onBlocksRemoved?: (elements: readonly HTMLElement[]) => void
  /** Takes back a header the alternate-screen seat borrowed, through the
   *  party that bought it (nocx-evj4b.1.9). While a program owns the pane the
   *  running header is seated out of its block and the CONTROLLER holds that
   *  reference; a block displaced in that state must not reparent the node
   *  behind its back, or the controller keeps pointing at it and the next
   *  fullscreen exit prepends it into whichever block is running then. Absent
   *  in a bare-bones embedding: nothing was ever seated, and the manager
   *  prepends nothing. */
  reclaimSeatedHeader?: () => void

  /** Paints rows read from the backend's block artifact. */
  paintStoredRows?: (block: HTMLElement, rows: StoredBlockRows, reserve?: boolean) => void
  /** Runs a mutation that changes the transcript's shape — the freeze swaps a
   *  block's whole element — and leaves a reader who has scrolled away exactly
   *  where they were (nocx-3wmve). The scroller and the reader's place are the
   *  controller's, so this manager asks rather than reaching for
   *  `scrollTop` itself. Absent in a bare-bones embedding, and then nothing
   *  is held (there is no reader to keep). */
  holdReaderPlace?: (mutate: () => void) => void
  /** What a session is called TO A PERSON, for a tool block whose call named
   *  one (nocx-vnzek). The manager holds no pane list, so the caller that
   *  does supplies the tab strip's own derivation
   *  (PaneManager.sessionDisplayName); the paint rule built on it lives in
   *  scrollback/tool-call-title.ts. Absent in a bare-bones embedding, and
   *  then a session simply cannot be named — never rendered as its id. */
  sessionName?: (sessionId: string) => string | null
  /** The durable text of one ANSWER entry, for the copy path (nocx-v13pd).
   *  The manager holds no socket, so the caller that does supplies the
   *  reader (restore-client.answerTextForEntry). Absent in a bare-bones
   *  embedding, and then copying an answer refuses rather than falling back
   *  to the painted text. */
  answerText?: AnswerTextSource
  /** Reads back what a tool call returned (nocx-hp8p2.13). The manager holds
   *  no socket, so the caller that does supplies the reader. Absent in a
   *  bare-bones embedding, and then a call draws NO expansion at all — an
   *  offer that leads nowhere is worse than no offer, because it says the
   *  result is one click away when nothing can fetch it. */
  toolResult?: ToolResultSource
  inspectStep?: (step: StepInspection) => void
  /** What a RUNNING block's ⋮ menu can do about the command in it
   *  (nocx-92gfl, nocx-23rph). Passed straight to every running block this
   *  manager opens; this manager neither summons nor signals anything.
   *  Absent in a bare-bones embedding, and then the menu is what it was. */
  runningActions?: RunningBlockActions
  /** The document's visibility, for the running duration ticker
   *  (`_startTicker`): the app has ONE owner for `document.hidden`
   *  (app-visible.ts — "panels must not read document.hidden themselves or
   *  each invent a subtly different gate"; enforced by grant.test.ts's
   *  "keeps direct document visibility reads in the app visibility
   *  module"), so this manager reads it through that module too rather
   *  than a second raw read. Defaults to a fresh `createAppVisibility()`
   *  when absent; a caller that already holds the application's one
   *  instance (sidebar.tsx) may pass it instead. Injectable mainly so a
   *  test can supply a fake without touching the real `document`. */
  appVisibility?: AppVisibility
}

/** The key of one reserved step seat: the ledger action entry the turn's
 *  announcement named. Two overlapping turns cannot name the same action,
 *  because the action entry is the ledger's own id. */
type ActionSeatKey = string

/** Where a turn reserved the seat for one announced action, and which turn
 *  reserved it. The turn is kept so a seat can only ever be filled by the
 *  turn whose announcement created it. */
interface ActionSeat {
  readonly turnEntryId: string
  readonly anchor: Comment
}

/** One block's elapsed-time ticker (see `_startTicker`): the interval, the
 *  visibility listener it installed, and the document that listener went
 *  onto. The map in `BlockManager` owns one of these per ticked block. */
interface BlockTicker {
  timer: ReturnType<typeof setInterval> | null
  /** The tab-visibility listener this block's ticker installs — a fresh one
   *  per block, so the timer's own lifetime (`_startTicker`/`_stopTicker`)
   *  is what owns it rather than a listener that outlives every block this
   *  manager will ever make. */
  visibility: () => void
  /** The document the visibility listener went onto — the block's own, so
   *  removing it never reaches for a global `document` that may be gone. */
  document: Document
}

export class BlockManager {
  private _blocks: BlockRecord[] = []
  /** Answer blocks (nocx-x8s2.2): the assistant's streamed replies, kept
   *  OUT of _blocks because they have no accepted screen range — the freeze,
   *  serialize and reconstruction paths iterate _blocks and must never see
   *  a record with sentinel lines. They share the id space and the DOM
   *  selection API; the ask surface drives them through AnswerBlockHandle
   *  only. */
  private _answerBlocks: AnswerBlockRecord[] = []
  /** EVERY element this manager has put into `.scrollback-inner`: live
   *  command blocks, answer blocks, the restored past and the boundary that
   *  labels it. The typed lists above exist for what each KIND of block
   *  needs (a freeze range, a question); this exists for the one thing they
   *  share — they are the scrollback, and `clear` empties the scrollback.
   *
   *  So `clearAll` walks this and nothing else. Before it, restored blocks
   *  were inserted straight into the container by the controller, past the
   *  manager, and `clear` left the whole previous session on screen under
   *  its "Previous session" line because `clearAll` had no list that named
   *  it (nocx-0zb1m). A second list to look in would have been the same
   *  defect with a third thing to keep in step. */
  private _owned = new Set<HTMLElement>()
  private _nextId = 1
  private _now: () => number
  private _onBlockFrozen?: (rec: BlockRecord) => void
  private _onBlocksRemoved?: (elements: readonly HTMLElement[]) => void
  private _scrollbackInner: HTMLElement
  private _liveContainer: HTMLElement
  private _runningBlock: BlockRecord | null = null
  private _cmdStartTime: number | null = null
  /** Currently selected block id, or null if none selected (P1-8). */
  private _selectedBlockId: number | null = null
  private _snapshotStore: CommandSnapshotStore
  private _onDeferredFreeze?: (rec: BlockRecord) => void
  private _paintStoredRows?: (block: HTMLElement, rows: StoredBlockRows, reserve?: boolean) => void
  private _holdReaderPlace?: (mutate: () => void) => void
  private _reclaimSeatedHeader?: () => void
  private _visible = true
  /** Hidden paints belong to their DOM owner, not a second block registry.
   *  Removed/replaced owners can be collected without draining a strong queue. */
  private _deferredStoredPaint = new WeakMap<
    HTMLElement,
    { rows?: StoredBlockRows; unreadable?: boolean }
  >()
  /** Rows parked for an entry the binding has not named yet, with the hold
   *  the delivery carried. The hold is computed from the painted frame at
   *  delivery time and must survive the parking: draining it without the
   *  hold paints the whole artifact, and a quiet command never widens it
   *  (nocx-4y82c.1.1). */
  private _pendingStoredRows = new Map<string, { rows: StoredBlockRows; upTo?: number | null }>()
  /** The tab strip's answer to "what is this session called to a person",
   *  handed to every tool block this manager draws (nocx-vnzek). */
  private _sessionName?: (sessionId: string) => string | null
  /** Reader for an answer's durable text — handed to the copy menu of every
   *  answer block this manager frames (nocx-v13pd). */
  private _answerText?: AnswerTextSource
  /** Reads back what a tool call returned — see BlockManagerOpts. */
  private _toolResult?: ToolResultSource
  private _inspectStep?: (step: StepInspection) => void
  private _runningActions?: RunningBlockActions
  /** The one owner of `document.hidden` (app-visible.ts) — see
   *  BlockManagerOpts.appVisibility. Owned by this manager when the caller
   *  did not supply one, so `dispose()` destroys it exactly then. */
  private _appVisibility: AppVisibility
  private _ownsAppVisibility: boolean
  /** The attempt id the running block is bound to (ADR-0024 §7 projection).
   *  Set when the published running fact binds the block; cleared when the
   *  block freezes or the scrollback is cleared. */
  private _attemptId: string | null = null
  /** Completions whose LOGICAL freeze has landed and whose block waits for
   *  the backend's block.closed, keyed by entry (the attempt id). Closed by
   *  `blockClosed`, and by exactly one other path: `settleWithoutBackend`,
   *  when the session that would send block.closed is gone from this pane,
   *  so nothing ever will. Nothing closes one on a timer — that would be
   *  the client deciding the end a second time — so while the session is
   *  this pane's, an entry the backend never closes stays open, which is the
   *  honest state of a block whose rows are not known to be whole. Clearing
   *  the scrollback (`clearAll`, a clear boundary) forgets waiters along
   *  with their blocks; it closes none.
   *
   *  WAITING HERE IS ABOUT ROWS AND BOUNDARY, NEVER ABOUT THE HEADER
   *  (ALX-2804): the logical freeze has already settled the status, the
   *  exit code and the duration, and it draws them — spinner and signal
   *  controls off — while this map still holds the record. So a block
   *  parked here reads as finished, which it is; the seal only says which
   *  rows are its own. */
  private _awaitingClose = new Map<
    string,
    {
      /** Already logically frozen, still in `_blocks`, never the running
       *  block. */
      rec: BlockRecord
      /** The terminal status the logical freeze applied — handed to the
       *  DOM exactly as the event decided. */
      status: FrozenStatus
      endLine: number
      /** Where the block ran, as the pane stood when it ENDED: by its
       *  block.closed an environment entry has moved the pane to the far
       *  host, and the local `ssh` block must not be labelled with it. */
      location: string
    }
  >()
  /** block.closed notifications that arrived BEFORE their completion — the
   *  two cross the socket in either order. Consumed by the completion that
   *  names the entry, or cleared when the session ends or scrollback clears.
   *  Burst size cannot retire an entry whose completion is still in flight. */
  private _closedEarly = new Map<string, BlockScreenAnchor | null | undefined>()
  /** WHERE A TURN'S `run` BLOCK BELONGS, KEYED BY THE ACTION IT ANNOUNCED
   *  (ADR-0040, ALX-2838).
   *
   *  A turn's `run` call is announced BEFORE the command is submitted, and
   *  the command is then submitted through the ordinary path — the same
   *  `startBlock` a person's line takes, because it is the same thing
   *  happening. The announcement names the exact action (actionEntryId), so
   *  the turn reserves THAT action's seat and nothing else: no claim on "the
   *  next block that opens", which an unrelated command could take.
   *
   *  A seat is filled only by proof — the authenticated lifecycle start
   *  bound to the same submission and action (terminal-content's
   *  seatActionBlock). Announced and never proven, it stays empty: the
   *  command's block then remains a standalone block, which is the honest
   *  fallback, and never a false nesting. The turn drops its seats at its
   *  close, so an action that never reached a block cannot adopt one later. */
  private readonly _actionSeats = new Map<ActionSeatKey, ActionSeat>()
  private readonly _disposeStepLabels?: () => void
  private _stepFrame: {
    owner: BlockRecord
    snapshot: ScreenSnapshot
    generation: number
  } | null = null
  private readonly _stepOutputListeners = new Set<() => void>()

  constructor(scrollbackInner: HTMLElement, liveContainer: HTMLElement, opts: BlockManagerOpts) {
    this._scrollbackInner = scrollbackInner
    this._liveContainer = liveContainer
    this._now = opts.now ?? (() => performance.now())
    this._snapshotStore = opts.snapshotStore
    this._onDeferredFreeze = opts.onDeferredFreeze
    this._onBlockFrozen = opts.onBlockFrozen
    this._onBlocksRemoved = opts.onBlocksRemoved
    this._paintStoredRows = opts.paintStoredRows
    this._holdReaderPlace = opts.holdReaderPlace
    this._reclaimSeatedHeader = opts.reclaimSeatedHeader
    this._sessionName = opts.sessionName
    this._answerText = opts.answerText
    this._toolResult = opts.toolResult
    this._inspectStep = opts.inspectStep
    this._runningActions = opts.runningActions
    this._ownsAppVisibility = opts.appVisibility === undefined
    this._appVisibility = opts.appVisibility ?? createAppVisibility()
    if (this._inspectStep) {
      this._disposeStepLabels = createRoot((dispose) => {
        createEffect(() => {
          locale()
          refreshStepLabels(this._scrollbackInner, this.liveBlock?.stepTrigger)
        })
        return dispose
      })
    }
  }

  /** THE ONE DOOR into `.scrollback-inner`. Everything this manager shows
   *  goes through here and is remembered, so a new kind of child cannot be
   *  added without `clearAll` already knowing how to take it away.
   *
   */
  private _own(el: HTMLElement, before: ChildNode | null): void {
    this._scrollbackInner.insertBefore(el, before)
    this._owned.add(el)
    this._refreshFirstEntry()
    // A restore can cross a visibility change before its elements are owned.
    if (this._visible) {
      this._flushStoredPaint(el)
      for (const block of el.querySelectorAll<HTMLElement>('.cmd-block')) {
        this._flushStoredPaint(block)
      }
    }
  }

  /** Keep exactly one top-level entry marked as the transcript's FIRST
   *  (spec 2026-09-15 §1.5): assigned structurally, here, whenever the
   *  stack's own membership changes — never recomputed from scroll offset
   *  or viewport visibility, and never left to `:first-child`, which is not
   *  a general test for "first visible command" (a restore boundary, a
   *  reconnect line and a command block are three different element types
   *  sharing one leading position). `.cmd-block` and `.scrollback-restore-
   *  boundary` are the only "entries" for this purpose — the live region
   *  never carries the leading rule, whether it is the stack's child or a
   *  running block's body (ADR-3kqrem7v), and a block nested inside a turn is not
   *  a TOP-LEVEL entry at all. */
  private _firstEntry: HTMLElement | null = null

  private _refreshFirstEntry(): void {
    let first = this._scrollbackInner.firstElementChild as HTMLElement | null
    while (
      first &&
      !first.classList.contains('cmd-block') &&
      !first.classList.contains('scrollback-restore-boundary')
    ) {
      first = first.nextElementSibling as HTMLElement | null
    }
    if (this._firstEntry === first) return
    if (this._firstEntry) delete this._firstEntry.dataset.firstEntry
    this._firstEntry = first
    if (first) first.dataset.firstEntry = 'true'
  }

  /** WHERE THE LIVE REGION BELONGS (nocx-hp8p2.8).
   *
   *  A running command's output is not inside its block: the block holds
   *  its header until the freeze, and the bytes are in
   *  `.terminal-live-container`. So the live region sits immediately AFTER the
   *  block whose output it is, and everything opened afterwards goes at the
   *  TAIL of the scrollback, below it.
   *
   *  BOTH HALVES ARE NEEDED AND NEITHER WORKS ALONE. With the region
   *  permanently last — what it was — an answer seated after the command
   *  block lands between the command and its own output, so a reply reads
   *  as spliced into the middle of `top`. Seating the answer after the
   *  region instead, with the region still last, puts the NEXT command
   *  ABOVE the answer that preceded it, because a new block inserts before
   *  the region too. Together they order both ways at once, and the order a
   *  person watched during the run survives the freeze: the rows move into
   *  the block and the emptied region stays where it is.
   *
   *  WHILE A COMMAND RUNS THE REGION IS NOT HERE AT ALL: it is that block's
   *  body, inside the block (ADR-3kqrem7v, `holdLiveInRunningBlock`), so this
   *  only seats it for the blocks that do not hold it and stands down while
   *  one does. A block nested inside a turn is followed at its turn's seat
   *  rather than inside it. */
  private _liveFollows(el: HTMLElement): void {
    // Held by a block: its seat is that block's body, and moving it out here
    // would take the rows away from the box whose output they are.
    if (this._liveContainer.parentElement !== this._scrollbackInner) return
    let seat: HTMLElement = el
    while (seat.parentElement !== null && seat.parentElement !== this._scrollbackInner) {
      seat = seat.parentElement
    }
    if (seat.parentElement !== this._scrollbackInner) return
    // A move is a removal and an insertion, and a removal drops the focus of
    // anything inside the region to <body>. The region is re-seated at the
    // authenticated start, when the grid has held the keyboard since the
    // submit and the person may be typing into the program that just
    // started — so every key between this move and the next focus call was
    // lost (nocx-askcb). The focus goes back where it was, in the same task,
    // and only if the region held it.
    const focused = document.activeElement
    const heldFocus = focused instanceof HTMLElement && this._liveContainer.contains(focused)
    this._scrollbackInner.insertBefore(this._liveContainer, seat.nextSibling)
    if (heldFocus && document.activeElement !== focused) focused.focus({ preventScroll: true })
  }

  /** THE LIVE REGION'S SEAT, IN TWO ANSWERS (ADR-3kqrem7v).
   *
   *  A running command's output is ONE block. While a command runs on the
   *  normal screen the controller's live region IS that block's body — its
   *  last child, below the rows the durable record already holds — so the
   *  block's box and its ground cover every row the command has written,
   *  past the first screenful and through the joint.
   *
   *  Everywhere there are NO blocks the region belongs to nothing: at the
   *  prompt, in a session with no shell integration, and under an
   *  alternate-screen program, which takes the pane and hides the block
   *  layer. There it is a direct child of `.scrollback-inner`, which is where
   *  the fullscreen rule and the idle height address it.
   *
   *  The manager seats it because the manager owns the block elements; the
   *  controller says WHEN, because the mode is the controller's own fact
   *  (`setRunning()` holds it, `setIdle()`/`setUnstructured()`/
   *  `enterFullscreen()` release it). Before ADR-0091 the region was a
   *  sibling in every mode, and the block's own surface ended one screenful
   *  into its output — the defect `nocx-zg3k3.14.26` was filed for. */
  holdLiveInRunningBlock(): void {
    const rec = this._runningBlock
    if (!rec) return
    if (this._liveContainer.parentElement !== rec.el) this._moveLive(rec.el, null)
  }

  /** Give the region back to the stack: the block it was inside, if any, no
   *  longer owns it. Seated immediately after that block, where the frozen
   *  body it becomes will be — the closing rows a completed block still shows
   *  until its `block.closed` reads below the block, never below a later
   *  answer. */
  releaseLiveRegion(): void {
    const host = this._liveContainer.parentElement
    if (host === this._scrollbackInner) return
    const after =
      host !== null &&
      host.parentElement === this._scrollbackInner &&
      host.classList.contains('cmd-block')
        ? host.nextSibling
        : null
    this._moveLive(this._scrollbackInner, after)
  }

  /** Move the region, and keep the keyboard in it. A DOM move is a removal
   *  and an insertion, and a removal drops the focus of anything inside the
   *  region to <body> — the person may be typing into the program that is
   *  running right now, so the focus goes back in the same task
   *  (nocx-askcb). */
  private _moveLive(parent: HTMLElement, before: ChildNode | null): void {
    const focused = document.activeElement
    const heldFocus = focused instanceof HTMLElement && this._liveContainer.contains(focused)
    parent.insertBefore(this._liveContainer, before)
    if (heldFocus && document.activeElement !== focused) focused.focus({ preventScroll: true })
  }

  /** Output and notices may be appended after the live region. Move those
   *  siblings ahead of it, never the region itself: removing its focused
   *  textarea would emit blur/focus intents even if focus is restored. */
  private _keepLiveBodyLast(block: HTMLElement): void {
    if (this._liveContainer.parentElement !== block) return
    while (this._liveContainer.nextSibling) {
      block.insertBefore(this._liveContainer.nextSibling, this._liveContainer)
    }
  }

  /** The last element belonging to `el`: its live output when the live
   *  region is this block's, the block itself otherwise. What anything
   *  seated after a block anchors on — the other half of `_liveFollows`,
   *  read from the seating side (nocx-hp8p2.8).
   *
   *  A FULLSCREEN SEAT BORROWS THE BLOCK'S HEADER (controller `_seatLive`),
   *  and it stands BETWEEN the block and the live region for as long as the
   *  program owns the pane: `[block, .cmd-header, liveContainer]`. Reading
   *  only `el.nextSibling` therefore answered `el`, and anything seated
   *  after the block landed above the live region and above the turns
   *  already standing there (ALX-3364). */
  tailOf(el: HTMLElement): ChildNode {
    let node: ChildNode | null = el.nextSibling
    while (node !== null && node !== this._liveContainer) {
      if (node instanceof HTMLElement && node.classList.contains('cmd-header')) {
        node = node.nextSibling
        continue
      }
      if (node.nodeType === Node.TEXT_NODE && node.textContent?.trim() === '') {
        node = node.nextSibling
        continue
      }
      return el
    }
    return node === this._liveContainer ? this._liveContainer : el
  }

  /** Put a COMMAND block in the tail of the scrollback, where every block a
   *  person opens goes. A block an Ask turn asked for is seated later, by
   *  `seatActionBlock`, on the proof that the authenticated start belongs to
   *  that action — never by "the next block that opens".
   *
   *  A nested block is still remembered by `_owned`: `clearAll` walks one
   *  list, and removing an element that has already gone with its parent
   *  does nothing (nocx-0zb1m — a second list to look in would be the same
   *  defect with a third thing to keep in step). */
  private _ownNext(el: HTMLElement): void {
    this._own(el, null)
    this._liveFollows(el)
  }

  /** The visual freeze REPLACES a block's element (`freezeBlock` swaps it in
   *  the DOM), so ownership moves with it. Without this the set would hold a
   *  detached element and miss the attached one — the exact shape of the
   *  defect this ownership was written to close. */
  private _reown(oldEl: HTMLElement, newEl: HTMLElement): void {
    this._owned.delete(oldEl)
    this._owned.add(newEl)
    // The running element carried `data-first-entry` when it was the
    // transcript's leading entry; `freezeBlock` built `newEl` from scratch
    // and does not know that, so the mark must be recomputed here rather
    // than copied — a copy would go stale the day two elements can freeze
    // at once.
    this._refreshFirstEntry()
  }
  /** The "working, nothing written yet" stand-in for the RUNNING command,
   *  inside the live region, where the first output line will be written
   *  (nocx-vnirv.1). ONE element, idempotently rebuilt: a new command
   *  replaces the previous command's stand-in. */
  private _showCommandIndicator(): void {
    this._clearCommandIndicator()
    this._liveContainer.appendChild(createWorkingIndicator())
  }

  private _clearCommandIndicator(): void {
    this._liveContainer.querySelector(':scope > .cmd-answer-typing')?.remove()
  }

  /** The first accepted backend frame proves command output arrived
   *  (nocx-vnirv.1). TerminalContent calls this for each accepted frame; the
   *  first call removes the stand-in and later calls are harmless. */
  noteCommandOutput(): void {
    this._clearCommandIndicator()
  }

  /**
   * Draw blocks the STORE holds ABOVE everything the live session has, and
   * mark where the past ends when it belongs to a previous session
   * (nocx-m3fqk).
   *
   * Inserted before the first child rather than appended, so restored blocks
   * keep the order they are given and a session that has already printed
   * something does not find its past underneath its present.
   *
   * When needed, the boundary is an element of its own rather than a class on
   * the last restored block: ADR-0019 §3 asks for the difference to be VISIBLE,
   * and a line saying where the previous session ended is what a person reads
   * — a block that merely looks a little different is not an answer to "is this
   * shell still running".
   *
   * It lives HERE, beside the live blocks, because one container may have
   * only one owner: the caller builds the elements, the manager is what puts
   * them on screen and what takes them off again (nocx-0zb1m). The caller
   * keeps the scroll decision, which is about the view and not about the
   * blocks.
   */
  restorePast(blocks: HTMLElement[], { previousSession = true } = {}): void {
    if (blocks.length === 0) return
    const anchor = this._scrollbackInner.firstChild
    for (const el of blocks) this._own(el, anchor)
    if (!previousSession) return
    const boundary = document.createElement('div')
    boundary.className = 'scrollback-restore-boundary'
    boundary.dataset.restoreBoundary = 'true'
    boundary.textContent = t('scrollback.previousSession', 'Previous session')
    this._own(boundary, anchor)
  }

  /** Apply a durable completion to a restored command without replacing its body. */
  completeRestoredBlock(
    entryId: string,
    status: 'success' | 'failure' | 'cancelled' | 'unknown',
    exitCode: number | null,
    durationMs: number | null,
  ): boolean {
    const isMatch = (candidate: HTMLElement): boolean =>
      candidate.dataset.restored === 'true' &&
      (candidate.dataset.restoredStatus === 'unreconciled' ||
        candidate.dataset.restoredStatus === 'unknown') &&
      candidate.dataset.restoredStatus !== status &&
      candidate.dataset.entryId === entryId &&
      candidate.dataset.blockKind === 'command'
    let block: HTMLElement | null = null
    for (const owned of this._owned) {
      if (isMatch(owned)) {
        block = owned
        break
      }
      for (const candidate of owned.querySelectorAll<HTMLElement>(
        '[data-restored="true"][data-entry-id][data-block-kind="command"]',
      )) {
        if (isMatch(candidate)) {
          block = candidate
          break
        }
      }
      if (block) break
    }
    if (!block) return false
    block.classList.remove('cmd-block-unreconciled')
    block.dataset.restoredStatus = status
    settleBlockOutcome(block, 'command', durationMs, { status, exitCode })
    return true
  }

  /**
   * Mark where a lost session ended and a NEW shell begins (nocx-rtzo4).
   *
   * The same element and the same sentence-with-a-rule as `restorePast`'s
   * boundary, because it answers the same question — "is this the shell that
   * printed the text above?" — and a second vocabulary for one concept is the
   * defect this repository names most often. Only two things differ, and both
   * follow from WHEN it is drawn: the wording, and the anchor. A restore puts
   * the past above a present that is already there; a reconnect turns the
   * present into the past, so the mark goes at the tail — below every block
   * the dead session left, and below the live region the dead session's last
   * command was writing into (nocx-hp8p2.8: the region belongs to that
   * block, not to the end of the scrollback).
   *
   * It says what actually happened rather than "reconnected". The shell is a
   * new one and the process the old shell was running may still be alive on
   * the far host, so a person reading the scrollback as one continuous session
   * would be wrong about which machine state their earlier commands left
   * behind. The line is where they find that out.
   */
  markReconnected(): void {
    const boundary = document.createElement('div')
    boundary.className = 'scrollback-restore-boundary'
    boundary.dataset.reconnectBoundary = 'true'
    boundary.textContent = t(
      'scrollback.newShell',
      'New shell — what the old shell started may still be running',
    )
    this._own(boundary, null)
  }

  /** An id for a block this manager did not create: a RESTORED one, built
   *  from the store and handed back to `restorePast` (nocx-m3fqk).
   *
   *  The number is renderer-internal selection state. Restored blocks expose
   *  their durable ledger entry id separately as `data-entry-id`; keeping the
   *  same counter here only prevents selection collisions inside the renderer.
   */
  nextRestoredId(): number {
    return this._nextId++
  }

  get blocks(): readonly BlockRecord[] {
    return this._blocks
  }

  /** Durable row ids for blocks mounted in this manager. A reconnect can
   *  miss block.grew/block.closed while the socket is down, so the mounted
   *  command transcript reconciles these entries from the store afterward. */
  storedRowEntryIds(): string[] {
    return [...new Set(this._blocks.flatMap((block) => (block.attemptId ? [block.attemptId] : [])))]
  }

  get runningBlock(): BlockRecord | null {
    return this._runningBlock
  }

  /** A completed block is still waiting for the backend's block.closed:
   *  its closing rows are not in the block yet, so the live terminal is
   *  still where they are on screen. */
  get closePending(): boolean {
    return this._awaitingClose.size > 0
  }

  get cmdStartTime(): number | null {
    return this._cmdStartTime
  }

  /** How long the running command has been running on this manager's own
   *  clock. It drives the header's running ticker, and it is the fallback a
   *  freeze with no attempt to ask uses; the FINISHED figure is the attempt's
   *  own (`attemptBlockMs`), never this one (ADR-tqjt5rkk). Null when no
   *  command is running. */
  elapsedCommandMs(): number | null {
    return this._cmdStartTime === null ? null : this._now() - this._cmdStartTime
  }

  /** The currently selected block id, or null (P1-8). */
  get selectedBlockId(): number | null {
    return this._selectedBlockId
  }

  /** Lazy container supplier bound to this manager's scrollback inner. */
  private _getContainer = (): HTMLElement => this._scrollbackInner

  /**
   * Deselect the currently selected block without clearing the block list.
   * Safe to call from keyboard handlers (P0-4: Escape deselects).
   */
  deselectAll(): void {
    if (this._selectedBlockId !== null) {
      const el = this._scrollbackInner.querySelector('.cmd-block-selected')
      if (el) el.classList.remove('cmd-block-selected')
      this._selectedBlockId = null
    }
  }

  /** Programmatic single-select, NON-toggle (the ask affordance's visual
   *  anchor — nocx-x8s2.2). The mouse path owns toggling; activation
   *  selects so the block the chip names reads as selected, but selection
   *  NEVER activates (AD-8: selection is copy). The single-select
   *  invariant (P1-8) holds: the id and the DOM class move together. */
  selectBlock(blockEl: HTMLElement): void {
    const prev = getSelectedBlock(this._scrollbackInner)
    if (prev && prev !== blockEl) prev.classList.remove(SELECTED_CLASS)
    if (!blockEl.classList.contains(SELECTED_CLASS)) blockEl.classList.add(SELECTED_CLASS)
    const rec = this._blocks.find((b) => b.el === blockEl)
    this._selectedBlockId = rec?.id ?? null
  }

  /**
   * Called by wireBlockSelection when a block's selection state changes.
   * Keeps _selectedBlockId in sync with single-select semantics (P1-8).
   */
  _onBlockSelected(blockId: number): void {
    if (this._selectedBlockId === blockId) {
      // Clicking the already-selected block deselects it
      this._selectedBlockId = null
      return
    }
    // Deselect previous
    if (this._selectedBlockId !== null) {
      for (const b of this._blocks) {
        if (b.id === this._selectedBlockId) {
          b.el.classList.remove('cmd-block-selected')
        }
      }
    }
    this._selectedBlockId = blockId
  }

  /**
   * Called by wireBlockSelection when a block is deselected.
   */
  _onBlockDeselected(blockId: number): void {
    if (this._selectedBlockId === blockId) {
      this._selectedBlockId = null
    }
  }
  /**
   * Bind the running block to an authenticated attempt (ADR-0024 §7
   *  projection): the block opened at app submit binds when the published
   *  running fact arrives, and the freeze/abandon paths require the match.
   */
  bindAttempt(attemptId: string): void {
    this._attemptId = attemptId
    if (this._runningBlock) {
      this._runningBlock.attemptId = attemptId
      const parked = this._pendingOutputAnchors.get(attemptId)
      if (parked) {
        this._pendingOutputAnchors.delete(attemptId)
        this.setOutputStartAnchor(attemptId, parked.anchor, parked.screen)
      }
      this._runningBlock.el.dataset.entryId = attemptId
      const pending = this._pendingStoredRows.get(attemptId)
      if (pending) {
        this._pendingStoredRows.delete(attemptId)
        this._runningBlock.storedRows = pending.rows
        // THE HOLD THE PARKED RESPONSE CARRIED (nocx-4y82c.1.1). It was
        // computed from the painted frame before the binding existed; dropping
        // it here drained the whole artifact over rows the grid still showed,
        // and a quiet command kept the overlap until its next frame.
        if (pending.upTo === null) this._runningBlock.storedUpTo = undefined
        else if (pending.upTo !== undefined) this._runningBlock.storedUpTo = pending.upTo
        const painted = this._paintedLines(this._runningBlock)
        if (painted !== null) this.paintStoredRows(this._runningBlock.el, painted)
      }
    }
  }

  /** THE RUNNING DRESS LEAVES AND NO OUTCOME TAKES ITS PLACE (ALX-2804).
   *
   *  The pane's editor is back at its prompt (`prompt_ready`) while the
   *  attempt this block is bound to stays OPEN: the kernel keeps it open on
   *  purpose, so a delayed authenticated start can still attach to it
   *  (lifecycle/state.ts's `pendingAttemptId`), and that is the state a
   *  remote shell leaves behind when its completion never reaches us. Both
   *  claims the running header makes are false here — the command is not
   *  known to be still executing, and it is not known to have finished — so
   *  this settles NEITHER: an exit code, a status or a duration would be
   *  invented, and the ledger never writes one for an attempt that did not
   *  complete. What leaves is the claim: the kit spinner, the `Running` word
   *  and its ticking figure, and the two signal controls, which answer only
   *  for the block that owns the running slot. What takes their place is one
   *  muted chip saying there is no result, so the silence cannot read as a
   *  successful command (a settled success is silent by design).
   *
   *  The FRAME stays (`data-variant="running"`, ADR-3kqrem7v) and so does
   *  `cmd-block-running`: both say whose body the live region is and how tall
   *  the header is — the pane's terminal fit is reserved against that 32px
   *  while the region is still this block's — not that the command is
   *  executing. Growing it here would move every row below, unheld.
   *
   *  Idempotent, like every other settle path: a second `prompt_ready` while
   *  the attempt stays open parks nothing twice. `unparkBlock` is its other
   *  half, on the same record and the same element.
   */
  parkBlock(attemptId: string): void {
    const rec = this.blockForAttempt(attemptId)
    if (rec === null) return
    this._parkRecord(rec)
  }

  /** Keep the refusal beside the retry control after the toast disappears.
   *  The spinner and clock still belong to the live command. Settlement
   *  replaces this same status word with the shell's result. */
  setStopDelivery(
    attemptId: string,
    delivery: 'delivered' | 'undelivered',
    message?: string,
  ): void {
    const rec = this.blockForAttempt(attemptId)
    if (!rec || rec.status !== 'running') return
    const failed = delivery === 'undelivered'
    rec.stopRequested = !failed
    // Replay carries only the verdict. Keep the notice's specific reason
    // until a retry lands or the command settles.
    rec.stopFailure = failed
      ? (message ??
        rec.stopFailure ??
        t(
          'terminal.stop.unreached',
          'The command could not be reached, so it may still be running.',
        ))
      : undefined
    this._renderStopDelivery(rec)
  }

  /** Rebuild the kit status from the attempt's model, including after repaint. */
  private _renderStopDelivery(rec: BlockRecord): void {
    const word = rec.stopStatusElement
    if (!word || rec.status !== 'running') return
    if (rec.stopFailure !== undefined) {
      updateMeta(word, [t('sessionSignal.failed', 'Stop failed')], {
        tone: 'danger',
        size: 'terminal',
        title: rec.stopFailure,
      })
    } else {
      updateMeta(word, [t('scrollback.chrome.running', 'Running')], {
        tone: 'accent',
        size: 'terminal',
      })
    }
  }

  /** The unparkable half: the attempt's `running` fact arrived again after the
   *  editor had already come back — the delayed start the kernel kept the
   *  attempt open for. THE SAME BLOCK returns to its running dress: same
   *  record, same element, so nothing opens a second block and nothing is
   *  rebound. The duration comes back through `_startTicker`, the one owner of
   *  that figure, from the original start time.
   */
  unparkBlock(attemptId: string): void {
    const rec = this.blockForAttempt(attemptId)
    const parked = rec?.parkedSignals
    if (rec === null || parked === undefined) return
    rec.parkedSignals = undefined
    // A settled block has an outcome now; its running signals must not
    // return over it. Only the bookkeeping is dropped in that case.
    if (rec.status !== 'running') return
    const right = this._headerRight(rec)
    if (right === null) return
    right.querySelector(':scope > .cmd-header-no-result')?.remove()
    for (const node of parked.nodes) node.removeAttribute('hidden')
    this._renderStopDelivery(rec)
    // THE KEYBOARD GOES BACK WHERE IT WAS (the guarantee this dress exists
    // under: availability never revokes a choice the person made). Only onto
    // nobody: a person who focused something else meanwhile keeps it.
    const focused = parked.focused
    if (focused !== null && focused.isConnected && isNobodyFocused(focused)) focused.focus()
    if (this._runningBlock === rec) this._startTicker(rec.el, rec.startedAt ?? this._now())
  }

  /** `parkBlock`'s body, for a record already in hand — `startBlock` parks the
   *  block it is displacing, which may have no attempt of its own. */
  private _parkRecord(rec: BlockRecord): void {
    if (rec.status !== 'running' || rec.parkedSignals !== undefined) return
    const right = this._headerRight(rec)
    if (right === null) return
    if (this._runningBlock === rec) this._stopTicker(rec.el)
    const doc = right.ownerDocument
    const hidden: HTMLElement[] = []
    let focused: HTMLElement | null = null
    for (const node of [...right.children]) {
      // THE DURATION AND ITS SEPARATOR STAY WITH THE TICKER: the resumed one
      // builds them again from the original start, so keeping them here would
      // leave two figures beside it.
      if (node.matches('.ui-meta[data-column="duration"], .ui-meta__sep')) {
        node.remove()
        continue
      }
      if (
        !node.classList.contains('ui-spinner') &&
        !node.hasAttribute('data-control') &&
        // The running word — the only other Meta a running header holds.
        !node.matches('.ui-meta')
      ) {
        continue
      }
      if (node === doc.activeElement) focused = node as HTMLElement
      node.setAttribute('hidden', '')
      hidden.push(node as HTMLElement)
    }
    const chip = createMeta([t('scrollback.noResult', 'no result')], {
      tone: 'dim',
      size: 'terminal',
    })
    chip.classList.add('cmd-header-no-result')
    placeHeaderChip(right, chip)
    rec.parkedSignals = { nodes: hidden, focused }
  }

  /** The header's right-hand group, whether the block holds its header or the
   *  controller has seated it in the alternate seat for a full-screen program
   *  (`rec.header`). */
  private _headerRight(rec: BlockRecord): HTMLElement | null {
    const header = rec.header ?? rec.el.querySelector<HTMLElement>(':scope > .cmd-header')
    return header?.querySelector<HTMLElement>(':scope > .cmd-header-right') ?? null
  }

  /** Attach a backend screen anchor, parking it if lifecycle binding has not
   *  arrived yet.
   *
   *  `screen` is the pane's installed-screen generation at the moment the
   *  anchor arrived, and it is recorded with the anchor rather than with the
   *  frame that later supplies the row: the anchor names an absolute row of
   *  THAT screen, and a hold measured against a later one would be a claim
   *  about a row space the block's rows were never written in (nocx-djx1u). */
  setOutputStartAnchor(entryId: string, anchor: BlockOutputStart, screen: number): void {
    const rec = this.blockForAttempt(entryId)
    if (!rec) {
      if (this._pendingOutputAnchors.size >= MAX_PENDING_STORED_ROWS) {
        const first = this._pendingOutputAnchors.keys().next().value
        if (first !== undefined) this._pendingOutputAnchors.delete(first)
      }
      this._pendingOutputAnchors.set(entryId, { anchor, screen })
      return
    }
    rec.outputAnchor = Object.freeze({ ...anchor })
    rec.outputAnchorScreen = screen
    rec.outputStart = undefined
    rec.outputStreamStart = anchor.fromRow
    rec.outputScreen = undefined
    rec.outputAnchorOffset = undefined
  }

  /** Consume only a frame accepted by the pane CellModel at or beyond the
   *  anchor revision and in its buffer instance. Resizing does not renumber
   *  absolute rows. The row it supplies belongs to the screen the
   *  anchor came from (`outputAnchorScreen`), which is what the running
   *  block's hold is taken against (nocx-djx1u). */
  acceptOutputStartFrame(snapshot: ScreenSnapshot): void {
    for (const rec of this._blocks) {
      if (rec === this._runningBlock) this._acceptStartFrame(rec, snapshot)
      const anchor = rec.outputAnchor
      if (!anchor) continue
      // A frame for another buffer is not evidence about this anchor. Keep
      // the last matching row, so a transient mismatch cannot release the
      // echo shift.
      if (
        snapshot.revision < anchor.screenRevision ||
        snapshot.state.bufferKind !== anchor.bufferKind ||
        snapshot.state.bufferInstance !== anchor.bufferInstance ||
        anchor.bufferKind !== 'normal'
      )
        continue
      // THE TWO NUMBERS, AND WHAT EACH ONE MEANS (nocx-4y82c.1.10). `row` is
      // the block's first output row in the SHARED SCREEN coordinate and is
      // ALREADY ABSOLUTE: the backend's screenRowAnchorLocked emits
      // `Row = base + cursorRow` (internal/sessionruntime/screen_capture.go),
      // and a frame's `state.baseRow` is that same coordinate. So the echo
      // shift — the row's position on the screen now — is `row - baseRow`,
      // and the hold — the rows the screen has passed since that first output
      // row — is `baseRow - row`. `fromRow` is the same row in a DIFFERENT
      // coordinate: the ordered rows stream, the index a stored row's `from`
      // carries, so it is what the body's slice maps through and it is never
      // added to `row`.
      rec.outputStart = anchor.row
      rec.outputScreen = rec.outputAnchorScreen
      const index = rec.outputStart - snapshot.state.baseRow
      if (index <= 0) {
        // The anchor names the first output row. Its preceding echo row is
        // already above the visible screen (or absent), so there is no shift.
        rec.outputAnchorOffset = 0
        continue
      }
      if (index >= snapshot.geometry.rows) {
        // THE ANCHOR IS BELOW THE BOTTOM EDGE (nocx-1ebrs.66.1.24). The row
        // is the command's FIRST output row, so this screen holds none of
        // that output: every row on it was written before the command,
        // including the rows a screen that lags the echo is still painting
        // after the running fact. Hiding the whole grid is what says so.
        // Dropping the anchor left the shift to `startOffset` — the row the
        // block was minted on, minted from this same lagging screen — and
        // once the base moved past that row it read as "no shift", which
        // painted the previous command's output into the running block.
        rec.outputAnchorOffset = snapshot.geometry.rows
        continue
      }
      rec.outputAnchorOffset = index
    }
  }

  /** Place a running block that has no output anchor yet by the row it
   *  opened on: every row above `startLine` was on the screen before the
   *  command started. The start anchor qualifies the row with its buffer, so
   *  a frame of another buffer places nothing. */
  private _acceptStartFrame(rec: BlockRecord, snapshot: ScreenSnapshot): void {
    const start = rec.startAnchor
    if (
      !start ||
      start.bufferKind !== 'normal' ||
      snapshot.state.bufferKind !== 'normal' ||
      snapshot.state.bufferInstance !== start.bufferInstance ||
      snapshot.revision < start.screenRevision
    ) {
      rec.startOffset = undefined
      return
    }
    const index = rec.startLine - snapshot.state.baseRow
    rec.startOffset = index <= 0 ? 0 : Math.min(index, snapshot.geometry.rows - 1)
  }

  /** The block whose body is still joined to the live grid: the one that
   *  holds `_liveContainer` as its child. It is the running block until the
   *  visual freeze moves the region out, and it stays this block across the
   *  LOGICAL freeze — the step that clears `runningBlock` while the card is
   *  still the running presentation and the grid below still shows the
   *  command's screen. The body's hold is needed for exactly as long as the
   *  two are joined (nocx-4y82c.1.1). */
  get liveBlock(): BlockRecord | null {
    const host = this._liveContainer.parentElement
    if (host !== null) {
      const joined = this._blocks.find((b) => b.el === host)
      if (joined !== undefined) return joined
    }
    return this._runningBlock
  }

  /** The screen already painted in the transcript. Only an open inspector
   *  needs to turn these cells into text. Keep the last owned frame while
   *  a completed command still holds the grid and awaits sealed rows. */
  setStepOutputFrame(snapshot: ScreenSnapshot | null, generation: number): void {
    if (!this._inspectStep) return
    const owner = this._runningBlock
    if (snapshot && owner && !owner.parkedSignals) {
      this._stepFrame = { owner, snapshot, generation }
    } else if (
      this._stepFrame &&
      (!snapshot || this._stepFrame.owner.el !== this._liveContainer.parentElement)
    ) {
      this._stepFrame = null
    } else {
      return
    }
    for (const changed of this._stepOutputListeners) changed()
  }

  private _commandStepOutput(rec: BlockRecord): string | undefined {
    let stored = rec.storedRows
    let liveRows: string[] = []
    const frame = this._stepFrame
    const anchor = rec.outputAnchor
    if (
      !stored?.sealed &&
      !rec.parkedSignals &&
      rec.el === this._liveContainer.parentElement &&
      frame &&
      frame.owner === rec &&
      anchor?.bufferKind === 'normal' &&
      frame.generation === rec.outputAnchorScreen &&
      frame.snapshot.state.bufferKind === anchor.bufferKind &&
      frame.snapshot.state.bufferInstance === anchor.bufferInstance &&
      frame.snapshot.revision >= anchor.screenRevision
    ) {
      const snapshot = frame.snapshot
      const passed = snapshot.state.baseRow - anchor.row
      // The stored artifact can lead the grid. Split at the first row
      // still on this screen, using the same stream coordinates as the
      // transcript's hold. The inspector reads the whole owned screen,
      // including rows the visible box may clip off its top.
      if (stored) stored = this._heldRows(stored, passed, anchor.fromRow)
      const from = Math.max(0, -passed)
      let end = snapshot.rows.length
      while (end > from && !snapshot.rows[end - 1].cells.some((cell) => cell.hasText)) end--
      liveRows = snapshot.rows.slice(from, end).map(paintedRowText)
    }
    if (stored?.lines.length) liveRows.unshift(storedBlockRowsText(stored))
    return liveRows.length ? liveRows.join('\n') : undefined
  }

  /** The block bound to an attempt id — running or frozen. */
  blockForAttempt(attemptId: string): BlockRecord | null {
    return this._blocks.find((b) => b.attemptId === attemptId) ?? null
  }

  /** Reserve the seat one announced `run` call will occupy among its turn's
   *  children. Keyed by the ledger action entry the announcement named, so
   *  the seat can only ever be filled by that action — never by "the next
   *  block that opens". A turn with no entry id yet, or an announcement that
   *  carries no action entry, reserves nothing: its command stays a
   *  standalone block, which is the honest answer to an unprovable step. */
  reserveActionSeat(turnEntryId: string, actionEntryId: string, children: HTMLElement): void {
    if (turnEntryId === '' || actionEntryId === '' || this._actionSeats.has(actionEntryId)) return
    const anchor = document.createComment('')
    children.insertBefore(anchor, children.querySelector(':scope > .cmd-answer-typing'))
    this._actionSeats.set(actionEntryId, { turnEntryId, anchor })
  }

  /** Drop one reserved seat — the request was withdrawn before the start
   *  proved it. The block the command opened (if any) stays where it is: it
   *  is a real command and never an attachment of the withdrawn step. */
  dropActionSeat(turnEntryId: string, actionEntryId: string): void {
    const seat = this._actionSeats.get(actionEntryId)
    if (seat?.turnEntryId !== turnEntryId) return
    seat.anchor.remove()
    this._actionSeats.delete(actionEntryId)
  }

  /** Seat the block the authenticated start opened into the step that asked
   *  for it, and only on proof: the caller has already established that the
   *  attempt's submission and its origin agree (terminal-content). The
   *  `rec` is the block the proven attempt opened, and the turn that reserved
   *  the seat must be the one the origin named — a seat left by a closed
   *  turn is not filled by a later command. Returns whether the block moved,
   *  so the caller can tell a proven seat from the standalone fallback. */
  seatActionBlock(rec: BlockRecord, turnEntryId: string, actionEntryId: string): boolean {
    const seat = this._actionSeats.get(actionEntryId)
    if (seat === undefined || seat.turnEntryId !== turnEntryId) return false
    this._actionSeats.delete(actionEntryId)
    const children = seat.anchor.parentElement
    if (!children || !children.parentElement?.parentElement) return false
    seat.anchor.replaceWith(rec.el)
    if (this._inspectStep) {
      const trigger = stepTrigger(
        {
          kind: 'command',
          owner: children,
          title: () => t('stepInspector.command', 'Command'),
          output: {
            read: () => this._commandStepOutput(rec),
            subscribe: (changed) => {
              this._stepOutputListeners.add(changed)
              return () => this._stepOutputListeners.delete(changed)
            },
          },
          facts: () => {
            const rows = rec.storedRows
            const missing = rows && (rows.droppedRows > 0 || rows.lostRows > 0 || rows.truncated)
            return {
              outcome: rec.parkedSignals
                ? 'parked'
                : rec.status === 'entered'
                  ? 'unknown'
                  : rec.status,
              startedAt: rec.stepStartedAt,
              durationMs: rec.durationMs,
              exitCode: rec.exitCode,
              payload: blockCommandText(rec.el),
              notice:
                rec.rowsUnreadable !== undefined
                  ? t('stepInspector.unreadable', 'Could not read result')
                  : missing
                    ? t('stepInspector.gap', 'Result has missing ranges')
                    : undefined,
            }
          },
        },
        this._inspectStep,
        '',
      )
      rec.stepTrigger = trigger
      placeCommandStep(rec.el, trigger)
    }
    this._owned.add(rec.el)
    this._liveFollows(rec.el)
    return true
  }

  /** The turn closed: every seat it reserved and never proved dies with it,
   *  so a `run` announced and never executed cannot adopt an unrelated block
   *  later (the rule the single claim used to carry). */
  private _dropActionSeatsOf(turnEntryId: string): void {
    for (const [actionEntryId, seat] of this._actionSeats) {
      if (seat.turnEntryId === turnEntryId) this.dropActionSeat(turnEntryId, actionEntryId)
    }
  }

  /** Pane visibility, independent of which visible split holds the keyboard. */
  setVisible(visible: boolean): void {
    if (this._visible === visible) return
    this._visible = visible
    if (!visible) return
    for (const owned of this._owned) {
      this._flushStoredPaint(owned)
      for (const block of owned.querySelectorAll<HTMLElement>('.cmd-block')) {
        this._flushStoredPaint(block)
      }
    }
  }

  private _flushStoredPaint(block: HTMLElement): void {
    const pending = this._deferredStoredPaint.get(block)
    if (!pending) return
    this._deferredStoredPaint.delete(block)
    if (pending.rows) this.paintStoredRows(block, pending.rows)
    if (pending.unreadable) {
      paintUnreadableRows(block)
      this._keepLiveBodyLast(block)
    }
  }

  /** The stored-row paint door for both live records and restored elements.
   *  Model acceptance precedes this call; hidden panes retain only its latest
   *  presentation until the same owner is shown. */
  paintStoredRows(block: HTMLElement, rows: StoredBlockRows): void {
    if (!this._visible) {
      this._deferredStoredPaint.set(block, { rows })
      return
    }
    this._deferredStoredPaint.delete(block)
    // EVERY DOOR RESPECTS THE HOLD (nocx-4y82c.1.1). The rows this door is
    // handed are the whole artifact; a running block may paint only the part
    // the painted screen has passed, whichever caller arrived here — a
    // binding that drained rows stashed before it, a hidden pane flushing
    // what it deferred, or a delivery. Measured: a late binding painted the
    // full 208 rows while the hold said 207, and the body showed the two rows
    // the grid still had.
    const painted = this._paintableRows(block, rows)
    const live = this._liveContainer.parentElement === block
    this._paintStoredRows?.(block, painted, live ? false : undefined)
    this._keepLiveBodyLast(block)
  }

  /** Apply the latest durable rows to the matching block — unless a
   *  response already applied (or pending) covers MORE of the stream, in
   *  which case this one arrived late and is dropped.
   *
   *  `upTo` bounds what the RUNNING block paints: the number of leading
   *  lines whose screen row the painted grid has already passed. The record
   *  is written when a row leaves the emulator's screen, and the frame that
   *  shows it gone reaches this client later — measured in the e2e container
   *  at apt's pace, a delivery led the painted screen by up to four rows on
   *  every batch. Painting the whole delivery put those rows in the body
   *  AND in the live grid below it: `Get:002, Get:003, Get:004, Get:001,
   *  Get:002…` on screen for a frame, the output running backwards at the
   *  joint. The rows are held, not dropped: `holdStoredRows` paints them as
   *  the screen catches up, so the body is one continuous run of rows in
   *  every frame.
   *
   *  `upTo` is the caller's live-screen answer (`terminal-content`'s
   *  `_rowsTheScreenPassed`), and null is the caller saying there is no such
   *  screen any more: the body then takes every row the record holds, and the
   *  hold is forgotten rather than kept for a frame that will not come
   *  (nocx-djx1u). The count is the painted screen's own, so it may also
   *  FALL: a pane that GROWS pulls rows back out of history onto the top of
   *  the screen, and the body must stop painting them again or the joint
   *  shows the same line twice (nocx-4y82c.1.1). */
  applyStoredRows(
    entryId: string,
    rows: StoredBlockRows,
    upTo?: number | null,
    reset = false,
  ): void {
    // `reset` is the reconnect's deliberate give-back (ADR-y45sp41c): the block
    // keeps its coordinates and height and drops its rows so the visible page
    // can be read first. It is not an older read, so nothing rejects it.
    const rec = this.blockForAttempt(entryId)
    const previous = rec?.storedRows ?? this._pendingStoredRows.get(entryId)?.rows
    const sameArtifact =
      previous?.artifactVersion !== undefined && previous.artifactVersion === rows.artifactVersion
    const previousStart = previous?.outputStartRow ?? 0
    const outputStart = rows.outputStartRow ?? 0
    if (!reset && sameArtifact && outputStart < previousStart) return
    // Loaded lines are a cache, not a revision (ADR-40d9xt5n): retention can
    // remove the last loaded row while the durable span stays put or grows, so
    // a smaller cache at an unchanged end is accepted. TerminalContent orders
    // one entry's reads (pages and refreshes share a chain, ADR-y45sp41c §3);
    // within one artifact the durable end is the remaining freshness check,
    // and a replaced artifact is accepted whatever its span, because its rows
    // share no index with the cache it replaces.
    const end = rows.endRow
    const previousEnd = previous?.endRow
    const behind =
      sameArtifact && end !== undefined && previousEnd !== undefined && end < previousEnd
    if (!reset && behind) return
    if (!rec) {
      // A NEW entry may push the ring past its bound; re-setting one
      // already held must not — it stays at its original age.
      if (
        !this._pendingStoredRows.has(entryId) &&
        this._pendingStoredRows.size >= MAX_PENDING_STORED_ROWS
      ) {
        const oldest = this._pendingStoredRows.keys().next().value
        if (oldest !== undefined) this._pendingStoredRows.delete(oldest)
      }
      this._pendingStoredRows.set(entryId, { rows, upTo })
      return
    }
    rec.storedRows = rows
    rec.rowsUnreadable = undefined
    // THE COUNT FOLLOWS THE SCREEN, BOTH WAYS. It used to only ever widen,
    // because a delivery that leads the painted frame must not un-paint rows
    // the frame still shows — but the screen itself can move the other way:
    // a pane that grows pulls rows back out of history onto its top, the
    // painted screen has passed two fewer rows, and a bound that refused to
    // fall kept the body painting them while the grid showed them again
    // (measured on webkit under load: `GET-207, GET-208` in the body and the
    // same two rows at the top of the grid, nocx-4y82c.1.1). The caller is
    // what makes the smaller count safe: it is offered only from the painted
    // screen, and the paint's own diff removes what the slice omits.
    if (upTo === null) rec.storedUpTo = undefined
    else if (upTo !== undefined) rec.storedUpTo = upTo
    const painted = this._paintedLines(rec)
    if (painted !== null) this.paintStoredRows(rec.el, painted)
  }

  /** The rows one paint may show, for the block it is painting: the whole
   *  artifact for every block but the running one, which stops where the
   *  painted screen has stopped. The one place the hold is applied, so a door
   *  that was handed the full rows cannot paint them. */
  private _paintableRows(block: HTMLElement, rows: StoredBlockRows): StoredBlockRows {
    const rec = this._blocks.find((b) => b.el === block)
    const live = this._liveContainer.parentElement === block
    if (rec === undefined || rec.storedUpTo === undefined) return rows
    if (!live) return rows
    return this._heldRows(rows, rec.storedUpTo, rec.outputStreamStart ?? 0)
  }

  /** The rows a hold allows, selected BY THEIR OWN `from` — never by array
   *  length. `from` counts from the block's first output row, so a record
   *  whose head was lost starts later than the hold assumes, and a CAPPED
   *  artifact keeps a head and a tail with a gap between them
   *  (`from: [0, 1, 900, 901]`): slicing the array by the hold paints the
   *  tail rows a grown pane pulled back onto the grid, duplicating them above
   *  it (nocx-4y82c.1.1). The body may paint exactly the lines whose `from`
   *  is below the boundary the painted screen names.
   */
  private _heldRows(rows: StoredBlockRows, limit: number, streamStart = 0): StoredBlockRows {
    const boundary = streamStart + Math.max(0, limit)
    const lines = rows.lines.filter((line) => line.from >= streamStart && line.from < boundary)
    if (lines.length === rows.lines.length) return rows
    // A HELD BODY RESERVES ONLY WHAT IT MAY PAINT (ADR-y45sp41c). The
    // coordinates describe the whole artifact, but the rows past the hold are
    // waiting for the screen — reserving their height here would grow the
    // block before its rows arrive, which is the "room first, rows later"
    // frame e2e/output-jitter.spec.ts exists to catch. The hold's rows are
    // painted, and the block grows with them, exactly as it did before pages.
    return {
      ...rows,
      lines,
      firstRow: lines[0]?.from ?? rows.firstRow,
      lastRow: lines[lines.length - 1]?.from ?? rows.lastRow,
      endRow: (lines[lines.length - 1]?.from ?? rows.firstRow ?? 0) + 1,
      rowCount: lines.length,
      retainedRanges: loadedRowRanges(lines),
      reserve: false,
    }
  }

  /** The part of a block's stored rows its body may paint: all of them,
   *  except the running block's, which stops where the painted screen has
   *  stopped (`applyStoredRows`'s `upTo`). */
  private _paintedLines(rec: BlockRecord): StoredBlockRows | null {
    const rows = rec.storedRows
    if (rows === undefined) return null
    const limit = rec.el === this._liveContainer.parentElement ? rec.storedUpTo : undefined
    if (limit === undefined) return rows
    return this._heldRows(rows, limit, rec.outputStreamStart ?? 0)
  }

  /** Release every held row: paint the running block's body whole.
   *
   *  The hold is a bet about a screen THIS pane is still painting, and the bet
   *  is lost in the step that ends that screen — a cut, a rebind, an
   *  attachment that falls away. The pane calls this there (with the news that
   *  the count it offers from now on belongs to no screen in hand:
   *  terminal-content's `_rowsTheScreenPassed`), and the rows it was holding
   *  back for a frame that will not come are painted in this same step. Held
   *  rows are only ever held against a screen that is still arriving; when it
   *  stops, the transcript keeps the output (e2e/connection-overlay.spec.ts
   *  measured nine of forty-one rows kept for the rest of a command). */
  releaseHeldRows(): void {
    const rec = this.liveBlock
    if (rec === null || rec.storedUpTo === undefined) return
    rec.storedUpTo = undefined
    const painted = this._paintedLines(rec)
    if (painted !== null) this.paintStoredRows(rec.el, painted)
  }

  /** Take the running block's body to where the painted screen has now
   *  reached — the other half of `applyStoredRows`'s hold, and the same
   *  answer: a count while the screen that supplied the block's row space is
   *  the live one, null when it is over. Null is the RELEASE, applied here in
   *  the paint that follows it, so the rows come back in the same frame the
   *  screen's generation ends (nocx-djx1u). Answers whether anything was
   *  painted, so the caller holds the tail in the same task. A no-op for a
   *  block that is not running: a frozen body has no live grid to stay
   *  disjoint from.
   *
   *  THE COUNT IS SET, NOT MERGED. This is the painted screen's own answer,
   *  so a smaller one is the screen taking rows back onto its top (a pane
   *  that grew) and the body must stop painting them; a merge that only ever
   *  widened left the same two lines in both bodies for a frame
   *  (nocx-4y82c.1.1). */
  holdStoredRows(entryId: string, upTo: number | null): boolean {
    const rec = this.blockForAttempt(entryId)
    if (rec === null || rec.el !== this._liveContainer.parentElement) return false
    if (rec.storedRows === undefined) return false
    if (upTo === null) {
      if (rec.storedUpTo === undefined) return false
      rec.storedUpTo = undefined
    } else {
      if (upTo === rec.storedUpTo) return false
      rec.storedUpTo = upTo
    }
    const painted = this._paintedLines(rec)
    if (painted !== null) this.paintStoredRows(rec.el, painted)
    return true
  }

  /** The latest read of an entry's stored rows FAILED (nocx-2v80t.3.27):
   *  say so on its block. Rows an earlier read painted stay — they are
   *  true; the notice says the rest could not be read. A block not bound
   *  yet has nowhere to say it: the read that follows its binding (the
   *  closing notification's, or the run's own) is the one that decides. */
  markRowsUnreadable(entryId: string, reason: string): void {
    const rec = this.blockForAttempt(entryId)
    if (!rec) return
    rec.rowsUnreadable = reason
    if (!this._visible) {
      const pending = this._deferredStoredPaint.get(rec.el)
      this._deferredStoredPaint.set(rec.el, { ...pending, unreadable: true })
      return
    }
    paintUnreadableRows(rec.el)
    this._keepLiveBodyLast(rec.el)
  }

  /**
   * Say, on the block itself, that nothing recorded this command's outcome
   * (nocx-2vb9y).
   *
   * The freeze is unconditional and the ledger record is not, so a finished
   * command can carry its authenticated exit status and exist nowhere else —
   * no history row, and no `A command finished` notification, because the
   * backend was never told. ABSENCE CANNOT CARRY THAT: a line typed at the
   * native prompt is unrecorded by design (its text may be a literal
   * password), and it renders exactly the same. So the difference is stated
   * rather than left to be inferred from a receipt that is not there.
   *
   * A muted chip in the header's own vocabulary, not a new surface: it sits
   * with the duration and the exit status, through the same placement rule,
   * because it is the same kind of fact about the same command. The word is
   * `not recorded` and not an error word — the command ran, and it succeeded
   * or failed on its own terms; what failed is nocx's memory of it.
   *
   * Idempotent by the chip's own identity class: the report that drives this
   * can arrive more than once for one attempt, and a second chip would read
   * as a second fact.
   */
  markUnrecorded(attemptId: string): void {
    const rec = this.blockForAttempt(attemptId)
    if (rec === null) return
    rec.el.dataset.recorded = 'no'
    const right = rec.el.querySelector('.cmd-header-right')
    if (right === null || right.querySelector('.cmd-header-unrecorded') !== null) return
    const chip = document.createElement('span')
    chip.className = 'nocx-chip nocx-chip-muted cmd-header-unrecorded'
    chip.textContent = t('scrollback.notRecorded', 'not recorded')
    placeHeaderChip(right, chip)
  }

  /**
   * Start a new running block. Called on OSC 133 C.
   */
  /** Where this session is — `user@host`, or empty for a local shell. */
  private _location = ''
  private readonly _pendingOutputAnchors = new Map<
    string,
    { anchor: BlockOutputStart; screen: number }
  >()

  setLocation(location: string): void {
    this._location = location
  }

  startBlock(
    command: string,
    cwd: string,
    startLine: number,
    /** Who submitted the command (design §3.1, nocx-iadtt): the app-owned
     *  submit passes the minted author; a shell-originated block is the
     *  human's shell and defaults to 'shell'. */
    author: CommandAuthor = 'shell',
    startAnchor?: BlockScreenAnchor,
  ): BlockRecord {
    // A new authenticated start takes the live seat, never the previous
    // attempt's outcome: the attempt is the authority, and its own fact
    // decides how it ended (ADR-0024 §5 — see the two tests that hold this).
    if (this._runningBlock) {
      this._reclaimSeatedHeader?.()
      this._stopTicker(this._runningBlock.el)
      this._clearCommandIndicator()
      // AND IT STOPS CLAIMING TO RUN (ALX-2804). The seat is what
      // `RunningBlockActions.isActive` answers for, so `Interrupt`, `Stop`
      // and the spinner were a promise nothing could keep from the line
      // below on: a person pressed the controls and the click was dropped in
      // silence. Parked here, the displaced block keeps its command, its
      // rows and its status — which only its own fact may settle — and loses
      // the claim, so one pane never presents two commands as running (the
      // owner's invariant, ALX-2804).
      this._parkRecord(this._runningBlock)
    }

    const id = this._nextId++
    const startedAt = this._now()
    this._cmdStartTime = startedAt

    let stopStatusElement: HTMLSpanElement | undefined
    const el = createRunningBlock(
      id,
      command,
      cwd,
      this._location,
      this._getContainer,
      (bid, sel) => {
        if (sel) this._onBlockSelected(bid)
        else this._onBlockDeselected(bid)
      },
      this._snapshotStore,
      author,
      this._runningActions,
      (element) => {
        stopStatusElement = element
      },
    )
    this._ownNext(el)
    // The running command's BODY is the live region, and it goes INSIDE this
    // block (ADR-3kqrem7v): the block's box and its ground then cover every row
    // the command writes, which is what a person reads as one block. The
    // "working, nothing written yet" stand-in stands there, where the first
    // output line will be written (nocx-vnirv.1) — it is absolutely
    // positioned inside the live container (style.css,
    // .terminal-live-container.live-running > .cmd-answer-typing), so it
    // takes no flow height, and the box the controller measures and sizes is
    // exactly the box the frozen body replaces — nothing moves at the swap.
    // Removed by the first accepted output frame (noteCommandOutput) or by
    // the block's terminal freeze.
    this._moveLive(el, null)
    this._showCommandIndicator()

    const rec: BlockRecord = {
      id,
      command,
      cwd,
      author,
      durationMs: null,
      startedAt: this._cmdStartTime,
      exitCode: null,
      status: 'running',
      header: el.querySelector<HTMLElement>(':scope > .cmd-header') ?? undefined,
      startLine,
      startAnchor,
      // Output start is unknown until the backend publishes its screen anchor.
      endLine: startLine,
      cReceived: false,
      stopRequested: false,
      stopStatusElement,
      el,
    }
    this._blocks.push(rec)
    this._runningBlock = rec
    this._startTicker(el, startedAt)

    return rec
  }

  /**
   * Tick the running block's duration chip at the tenth-second cadence its
   * display needs (spec 2026-09-15 §1.7: `Running · 12.4s`) — 100ms, not
   * the old once-a-second interval a decimal digit could never have shown.
   *
   * ONE TICKER PER TICKED BLOCK, and the map is the owner. There can be two
   * at a time in a pane — a command still running, and the turn being asked
   * about it — and a single slot made the second block's start stop the
   * first block's figure. The entries still cannot accumulate the way an
   * unowned per-block timer would: every entry is removed by `_stopTicker`
   * for its own element, and the element leaving the document stops it from
   * the inside (see `paint`).
   */
  private readonly _tickers = new Map<HTMLElement, BlockTicker>()

  /** Start (or restart) the elapsed-time chip of ONE block, measured from the
   *  instant it started. `started` is the block's own figure, never
   *  `_cmdStartTime`: a turn and a command that run together have two. */
  private _startTicker(el: HTMLElement, started: number): void {
    this._stopTicker(el)
    const right = el.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')
    if (!right) return

    // Built LAZILY, the moment elapsed first crosses `DURATION_FLOOR_MS` —
    // never at header-build time, when it is always zero (round 3: bare
    // "Running" until there is a figure worth showing). Inserted right
    // before Stop/the ⋮ (whichever comes first in DOM — Stop always
    // precedes the ⋮ when both exist), the one place "Running · 12.4s
    // [Stop] [⋮]" puts it; a plain `right.appendChild` would instead land
    // it AFTER both, since they are appended by the caller once this
    // header already exists (createRunningBlock).
    let meta: HTMLSpanElement | null = null

    const paint = (): void => {
      // The block left the document — its pane was torn down without this
      // manager being told, or (in a test) the whole window closed under a
      // still-running block. Nothing is left to paint; stop the timer rather
      // than write into a DOM that is gone.
      if (!el.isConnected || el.ownerDocument.defaultView === null) {
        this._stopTicker(el)
        return
      }
      const elapsed = this._now() - started
      if (elapsed < DURATION_FLOOR_MS) return
      if (meta) {
        updateMeta(meta, [formatElapsed(elapsed, elapsedLabels())], {
          tone: 'muted',
          column: 'duration',
          size: 'terminal',
        })
        return
      }
      // Direct children only: the running header's first control may now be the
      // hidden-chat chip (ALX-3374), whose own button also carries
      // `data-block-control` and is NOT a sibling of this group's Metas.
      const before = right.querySelector(
        ':scope > [data-block-control], :scope > [data-block-actions]',
      )
      // The separator belongs to a GROUP and is only owed to one: a fast turn
      // drops `thinking` before the floor, so nothing precedes the figure and
      // a leading `·` would read as the missing half of a group.
      const hasLeading =
        before !== null ? before.previousElementSibling !== null : right.firstElementChild !== null
      if (hasLeading) right.insertBefore(createMetaSeparator({ size: 'terminal' }), before)
      meta = durationMeta(formatElapsed(elapsed, elapsedLabels()))
      right.insertBefore(meta, before)
    }
    // A hidden tab gains nothing from repainting ten times a second — this
    // PAUSES the timer itself rather than merely skipping the paint inside
    // it, and `visibilitychange` repaints once, immediately, on return.
    // The BOOLEAN comes from `this._appVisibility` (app-visible.ts), the
    // app's one owner of `document.hidden` — never a second raw read here
    // (grant.test.ts's "keeps direct document visibility reads in the app
    // visibility module"). Listening to `visibilitychange` directly is
    // still fine (dispatcher.ts, wake-report.ts and terminal-links/
    // armed.ts each do too, for their own different lifecycle questions,
    // per app-visible.ts's own header comment) — only the VALUE has one
    // owner, not the event.
    const resume = (): void => {
      const entry = this._tickers.get(el)
      if (!entry || entry.timer !== null) return
      entry.timer = setInterval(paint, 100)
      // The first paint can stop this ticker if the block has left the pane.
      paint()
    }
    const pause = (): void => {
      const entry = this._tickers.get(el)
      if (!entry || entry.timer === null) return
      clearInterval(entry.timer)
      entry.timer = null
    }
    const entry = {
      timer: null as ReturnType<typeof setInterval> | null,
      visibility: (): void => {
        if (this._appVisibility.visible()) resume()
        else pause()
      },
      document: el.ownerDocument,
    }
    this._tickers.set(el, entry)
    entry.document.addEventListener('visibilitychange', entry.visibility)
    if (this._appVisibility.visible()) resume()
    else paint()
  }

  /** Stop one block's ticker, or every block's when no element is named —
   *  which is what a cleared scrollback wants and nothing else does. */
  private _stopTicker(el?: HTMLElement): void {
    const entries: [HTMLElement, BlockTicker | undefined][] =
      el === undefined ? [...this._tickers] : [[el, this._tickers.get(el)]]
    for (const [node, entry] of entries) {
      if (!entry) continue
      if (entry.timer !== null) clearInterval(entry.timer)
      entry.document.removeEventListener('visibilitychange', entry.visibility)
      this._tickers.delete(node)
    }
  }
  /**
   * Freeze the running block on environment entry (N6): the ssh block freezes
   * with NO exit code, painted as neither success nor failure, and the
   * manager's running slot is freed for the remote commands that follow. The
   * model-level completion arrives later from the authenticated lifecycle
   * transition — this only paints the block.
   */
  freezeEntered(endLine: number): BlockRecord | null {
    const rec = this._runningBlock
    if (!rec) return null
    const status = this._logicalFreeze(rec, null, 'entered')
    // The backend seals the local interval at the entry and says
    // block.closed for it; the block closes on screen then.
    return this._closeOnBackend(rec, endLine, status) ? rec : null
  }

  /** The VISUAL half of every end the backend knows about: close the block
   *  on screen now if its block.closed already arrived, and otherwise park
   *  it until `blockClosed` names it. Answers whether it closed now. A block
   *  bound to no attempt has no entry the backend could name, so it closes
   *  at once — reached only through abandonUnbound's own case. */
  private _closeOnBackend(rec: BlockRecord, endLine: number, status: FrozenStatus): boolean {
    const id = rec.attemptId
    if (id === undefined) {
      this._freezeCard(rec, endLine, status)
      return true
    }
    if (this._closedEarly.has(id)) {
      const closeAnchor = this._closedEarly.get(id)
      this._closedEarly.delete(id)
      const anchoredRow = comparableCloseRow(rec.startAnchor, closeAnchor)
      this._freezeCard(rec, anchoredRow ?? endLine, status)
      return true
    }
    this._awaitingClose.set(id, { rec, status, endLine, location: this._location })
    return false
  }

  /** The session this pane was showing is gone (it exited, or the pane let
   *  it go for another): nothing will ever send block.closed for its blocks
   *  to this pane, so every block still waiting for one closes now, as it
   *  stands. The one place the pane closes a block on its own word, and
   *  only because the backend that would have said it no longer can. */
  settleWithoutBackend(): void {
    for (const [id, waiting] of [...this._awaitingClose]) {
      this._awaitingClose.delete(id)
      if (!this._blocks.includes(waiting.rec)) continue
      this._freezeCard(waiting.rec, waiting.endLine, waiting.status, waiting.location)
    }
    this._closedEarly.clear()
  }

  /** The LOGICAL freeze (u7uh.8): flip the block's record to its terminal
   *  state — status, exit code and duration land on the authenticated event
   *  alone; the running slot is freed and the ticker stops. The DOM is
   *  untouched: which rows belong to the block is the VISUAL freeze's
   *  question, and it waits for the backend's block.closed — nothing else
   *  (nocx-2v80t.3.27).
   *
   *  `blockMs` is the length the attempt itself reports (ADR-tqjt5rkk): the
   *  interval its two backend timestamps carry, printed by this block's header
   *  and compared by the composer's decision, so the figure a person reads and
   *  the figure the product acted on are one number. A freeze with no attempt
   *  to ask — an abandoned entry, a session that left — falls back to this
   *  manager's own clock, and an attempt whose fact carries no timestamps
   *  reports null, which the header prints as no duration at all. */
  private _logicalFreeze(
    rec: BlockRecord,
    exitCode: number | null,
    status: FrozenStatus,
    blockMs?: number | null,
  ): FrozenStatus {
    if (rec === this._runningBlock) {
      this._stopTicker(rec.el)
      this._clearCommandIndicator()
      this._cmdStartTime = null
      this._runningBlock = null
      this._attemptId = null
    }
    rec.durationMs =
      blockMs === undefined
        ? rec.startedAt === undefined
          ? null
          : this._now() - rec.startedAt
        : blockMs
    rec.exitCode = exitCode
    rec.status = status
    rec.stopFailure = undefined
    rec.stopStatusElement = undefined
    // A PARKED BLOCK IS SETTLED BY THIS, and the signals it held must never
    // come back: `settleBlockOutcome` below draws the outcome in their place,
    // so the parked nodes are dropped rather than left for a `running` fact
    // that can no longer describe this command (ALX-2804).
    rec.parkedSignals = undefined
    // THE RUNNING DRESS COMES OFF HERE, not at the block.closed that fixes
    // the boundary (ALX-2804). These are two questions with two owners: the
    // STATUS is settled by the authenticated event, the ROWS by the
    // backend's seal (nocx-2v80t.3.27). Leaving the header in its running
    // dress until the seal made a FINISHED command claim it was still going:
    // a spinner, a figure frozen mid-count (the ticker stops right above),
    // and `Interrupt`/`Stop` controls the manager had already stopped
    // answering to, so a person's click on them was silently dropped. An ssh
    // zsh session whose block.closed never came sat in `Running · 1.4s` with
    // both controls dead while the far shell was back at its prompt. The one
    // owner of a settled header draws it, exactly as the visual freeze will:
    // same status, same code, same duration, no second vocabulary.
    settleBlockOutcome(
      rec.el,
      'command',
      rec.durationMs,
      { status, exitCode },
      // The block is still the live body's owner and its 32px frame is what
      // the pane's fit is reserved against — see the parameter's own note.
      true,
    )
    // THE HOLD OUTLIVES THE LOGICAL FREEZE (nocx-4y82c.1.1). The card is
    // still the running presentation and the live grid is still under it until
    // the VISUAL freeze moves the region out, so an outstanding artifact
    // response landing in that window must still stop where the grid stops —
    // clearing it here painted the whole artifact over rows the screen still
    // showed, duplicating them until block.closed. `_freezeCard` ends the hold
    // when the grid leaves the block.
    return status
  }

  /** The VISUAL freeze: fix the block's boundary and replace its running
   *  element with the frozen one. The block body is deliberately empty until
   *  the backend's stored rows arrive; the client never decides what the
   *  command printed by reading its input buffer. */
  private _freezeCard(
    rec: BlockRecord,
    endLine: number,
    status: FrozenStatus,
    location = this._location,
  ): void {
    rec.endLine = endLine
    // EVERY DOM CHANGE OF THE FREEZE IS INSIDE THE ONE HELD MUTATION
    // (nocx-3wmve). The region leaving its block, the borrowed header going
    // back, the element swap and the body's paint are one change to the
    // transcript, and a reader scrolled into the output must not feel any of
    // them. They used to be split: `releaseLiveRegion()` ran BEFORE the hold, so
    // a nested command's live region moving out of its turn displaced the prose
    // the person was reading with the anchor taken afterwards — the one shape
    // the wrapper exists to stop.
    const swap = (): void => {
      // The region leaves before the element does: `freezeBlock` builds a frozen
      // element and swaps it in, and a child of the element it replaces would
      // leave the document with it — the terminal would vanish at the freeze
      // (ADR-3kqrem7v). The region goes back to the stack, right after the block
      // it has just stopped being the body of.
      //
      // AND ONLY IF IT IS THIS BLOCK'S (nocx-3wmve). The freeze now waits for
      // its sealed rows, and by the time they land another command may own the
      // live region: releasing it here would detach THAT block's grid — its
      // later rows bypass the hold and duplicate, and its own freeze would find
      // nothing to release.
      if (this._liveContainer.parentElement === rec.el) this.releaseLiveRegion()
      if (this._stepFrame?.owner === rec) this._stepFrame = null
      // THE HOLD ENDS WHERE THE GRID LEAVES THE BLOCK (nocx-4y82c.1.1): the
      // frozen card has no live screen under it, so it takes every row the
      // record holds. Inside the mutation, because it decides what the swap
      // paints.
      rec.storedUpTo = undefined
      // block.closed can finish independently of controller reconciliation.
      // Reclaim its borrowed header before replacing the old block so no
      // running chrome survives outside the frozen record (ADR-3kqrem7v).
      if (rec.header && rec.header.parentElement !== rec.el) rec.el.prepend(rec.header)
      rec.header = undefined
      const newEl = freezeBlock(
        rec.el,
        rec.id,
        rec.command,
        rec.cwd,
        location,
        '',
        rec.durationMs ?? 0,
        rec.exitCode,
        this._getContainer,
        (bid, sel) => {
          if (sel) this._onBlockSelected(bid)
          else this._onBlockDeselected(bid)
        },
        this._snapshotStore,
        status,
        rec.author,
        this._runningActions,
        rec.attemptId,
        // THE CARD IS BUILT WHOLE, BEFORE IT IS SWAPPED IN. The rows the
        // running block showed are the record's own (`rec.storedRows` — the
        // same backend rows, not the input buffer), and painting them into the
        // new element while it is still off the document means no layout can
        // ever see this block bodyless. Measured in the replay: built empty,
        // the clamp that followed the swap took a reader's scrollTop from 5956
        // to 2672 and left their row FAST-194 replaced by FAST-001.
        (el) => {
          if (rec.storedRows) this.paintStoredRows(el, rec.storedRows)
        },
      )

      if (rec.stepTrigger) placeCommandStep(newEl, rec.stepTrigger, this._holdReaderPlace)
      this._reown(rec.el, newEl)
      rec.el = newEl
      if (rec.storedRows) this.paintStoredRows(newEl, rec.storedRows)
    }
    if (this._holdReaderPlace) this._holdReaderPlace(swap)
    else swap()
    if (rec.rowsUnreadable !== undefined && rec.attemptId) {
      this.markRowsUnreadable(rec.attemptId, rec.rowsUnreadable)
    }
    // Anything that wanted to decorate this block had to wait for THIS
    // moment, because the line above threw the running element away. One
    // shot, cleared before it runs so a callback that re-enters cannot loop.
    const after = rec.afterVisualFreeze
    if (after !== undefined) {
      rec.afterVisualFreeze = undefined
      after()
    }
    // The visual freeze is complete: the frozen element is in the DOM.
    // Observers (the run tool's completion wait, nocx-tjppv) read the
    // block's completion from THIS moment. Fires after afterVisualFreeze,
    // so a waiter that sets that slot and an observer here never race.
    this._onBlockFrozen?.(rec)
  }

  /** Freeze the block bound to the attempt, from the attempt's authenticated
   *  completion (ADR-0024 §5, §7). Guards itself: only a COMPLETED attempt
   *  may freeze a block as success/failure, and only the block bound to that
   *  attempt — the kernel derivation freezeBlock() is the authority, and
   *  this keeps the DOM operation honest if a caller bypasses it.
   *
   *  The LOGICAL freeze — status, exit code, duration, freeing the running
   *  slot — lands on the authenticated event ALONE. The VISUAL freeze — the
   *  block closing on screen — lands on the backend's block.closed for this
   *  entry (nocx-2v80t.3.27): at once when it already arrived, and otherwise
   *  in `blockClosed` when it does (this returns null, so the caller knows
   *  the close is still to come). There is no fenceless exception: both
   *  kernels refuse a completion without its fence, and an interval the
   *  helper settles without SIGHTING the fence still reaches the
   *  coordinator and ends in block.closed (nocx-2v80t.3.29). */
  freezeFromAttempt(attempt: ExecutionAttempt, endLine: number): BlockRecord | null {
    if (attempt.state !== 'completed') return null
    const rec = this.blockForAttempt(attempt.id)
    if (!rec || rec.status !== 'running') return null
    const { code, status } = this._completedStatus(attempt, rec.stopRequested)

    // LOGICAL freeze — the authenticated event alone flips the block's
    // status, exit code and duration and frees the running slot.
    // The length the block reports is the attempt's own when its fact carries
    // both timestamps; a fact that cannot say (a replayed or foreign attempt)
    // keeps what this manager measured, which is what it always printed.
    const terminal = this._logicalFreeze(rec, code, status, attemptBlockMs(attempt) ?? undefined)
    return this._closeOnBackend(rec, endLine, terminal) ? rec : null
  }

  /** What a COMPLETED attempt paints — the exit code, and the status its
   *  header carries. One owner for the rule, because the running block and a
   *  displaced one are the same question (nocx-evj4b.1.9).
   *
   *  A nonzero exit is a failure UNLESS the block was sent a stop request
   *  through nocx (nocx-9bpeq.19): the backend's own completion fact never
   *  says why the process died — SIGINT's 130 and the escalation ladder's own
   *  143/137 read exactly like a program's own failure otherwise.
   *
   *  THE BACKEND'S OWN SETTLEMENT OUTRANKS THE PANE'S GESTURE (nocx-zas0d,
   *  review of 6830b43d, major 2). `stopRequested` is the pane's evidence that
   *  a person asked and the backend ACCEPTED — and for a Stop that arrived
   *  before the shell's start, acceptance is not delivery. The attempt's
   *  `signalDelivery` is the backend saying what actually happened, carried
   *  on the lifecycle fact so it survives a dropped frame and a reconnect: a
   *  notification a reconnect could lose must not be the only thing keeping a
   *  command that ran to its own end from being painted as one the person
   *  stopped. Absent (no Stop was ever accepted for this attempt) is the case
   *  where the pane's own mark is the whole evidence. */
  private _completedStatus(
    attempt: ExecutionAttempt,
    stopRequested: boolean,
  ): { code: number | null; status: 'success' | 'failure' | 'cancelled' } {
    const code = attempt.exitCode ?? null
    const stopped =
      attempt.signalDelivery === 'delivered'
        ? true
        : attempt.signalDelivery === 'undelivered'
          ? false
          : stopRequested
    const status = code === 0 ? 'success' : stopped ? 'cancelled' : 'failure'
    return { code, status }
  }

  /** The backend said this entry's block is closed (block.closed): its rows
   *  are whole. A block whose completion already landed closes on screen
   *  now; one whose completion has not arrived yet is remembered, and closes
   *  the moment it does. A notification for a block already closed, or for
   *  one this pane does not hold, changes nothing on screen. */
  blockClosed(entryId: string, screenAnchor?: BlockScreenAnchor | null): void {
    const waiting = this._awaitingClose.get(entryId)
    if (waiting !== undefined) {
      this._awaitingClose.delete(entryId)
      // A block cleared since its completion has nothing left to close.
      if (!this._blocks.includes(waiting.rec)) return
      const anchoredRow = comparableCloseRow(waiting.rec.startAnchor, screenAnchor)
      this._freezeCard(
        waiting.rec,
        anchoredRow ?? waiting.endLine,
        waiting.status,
        waiting.location,
      )
      // Settle around it only if no newer command owns the running slot.
      if (this._runningBlock === null) this._onDeferredFreeze?.(waiting.rec)
      return
    }
    const rec = this.blockForAttempt(entryId)
    if (rec !== null && rec.status !== 'running') return
    this._closedEarly.set(entryId, screenAnchor)
  }

  /** Freeze the running block bound to the attempt as abandoned: the
   *  attempt went `unknown` (loss, closure, native escape) — never
   *  successful, no reported exit code (ADR-0024 §5). The status lands now;
   *  the block closes on screen on the backend's block.closed, which the
   *  coordinator says for every attempt it abandons (nocx-2v80t.3.30) —
   *  unless `sessionGone`: an attempt the pane abandons because it let its
   *  session go has nobody left to say it, and closes at once. */
  abandonAttempt(
    attempt: ExecutionAttempt,
    endLine: number,
    sessionGone = false,
  ): BlockRecord | null {
    if (attempt.state !== 'unknown') return null
    const rec = this.blockForAttempt(attempt.id)
    if (!rec || rec.status !== 'running') return null
    // No interaction with the blocks awaiting their close: those belong to
    // older, already logically frozen blocks, never to the running block
    // being abandoned.
    const status = this._logicalFreeze(rec, null, 'unknown')
    if (sessionGone) {
      this._freezeCard(rec, endLine, status)
      return rec
    }
    return this._closeOnBackend(rec, endLine, status) ? rec : null
  }

  /** Freeze a running block that never bound to an attempt at all. The
   *  block opened at the app-owned submit and the domain it was submitted
   *  under has ended, so no start and no completion can ever name it: `exit`
   *  destroys the shell that would have sent both, and against a real sshd
   *  the start frame does not get out before the transport dies (nocx-mlyu).
   *  A BOUND block is not this method's business — its attempt goes unknown
   *  and abandonAttempt freezes it, with the attempt as the authority.
   *
   *  It closes at once, on the pane's own word, and that is deliberate
   *  (nocx-2v80t.3.30): the backend names a block by its attempt, and this
   *  block never had one, so no block.closed could ever name it. */
  abandonUnbound(endLine: number): BlockRecord | null {
    if (this._attemptId !== null) return null
    const rec = this._runningBlock
    if (!rec) return null
    const status = this._logicalFreeze(rec, null, 'unknown')
    this._freezeCard(rec, endLine, status)
    return rec
  }

  /**
   * Open a TURN in the scrollback (nocx-x8s2.2, ADR-0040): the question as
   * its header, and the blocks it causes as its CHILDREN, in order.
   *
   * A TURN IS ONE BLOCK THAT CARRIES WHAT IT CAUSED. Its children, top to
   * bottom, are the causal sequence exactly as it happened: a run of prose, a
   * tool call, more prose, a command with its real output, more prose. There
   * is no second answer body at the bottom and no fixed arrangement — the
   * order is the store's, and vertical position in a terminal is a claim
   * about time.
   *
   * WHAT THIS REPLACES, AND WHY (ADR-0040). The turn used to be drawn as
   * SEVERAL top-level blocks: the answer was one stored string, a command it
   * ran landed at the tail of the scrollback, and the only way to read in
   * order was to CUT the prose at the offset the call happened at and open a
   * continuation below the block. Every continuation then repeated the
   * question in its header under a `continued` badge, and the cut existed
   * only because the unit that was DRAWN (a run of prose) and the unit that
   * was STORED (the whole answer) disagreed. They are the same unit now: the
   * store writes `text` children, so the renderer draws the list it is given
   * and there is nothing left to cut, nothing to repeat, and no threshold at
   * which a run of calls is compacted — five calls are five blocks.
   *
   * Returns the handle the ask surface writes the turn through; nothing else
   * touches the turn's DOM.
   */
  addAnswerBlock(question: string, cwd: string, running?: RunningBlockActions): AnswerBlockHandle {
    const id = this._nextId++
    const el = createCommandBlock(
      'ask',
      id,
      question,
      cwd,
      this._location,
      '',
      null,
      null,
      // ask kind's in-progress word ("thinking") beside a live pulse. The
      // child marker stays for the whole run and is removed only when the
      // turn closes.
      'waiting',
      this._getContainer,
      (bid, sel) => {
        if (sel) this._onBlockSelected(bid)
        else this._onBlockDeselected(bid)
      },
      this._snapshotStore,
      // The default author, named because the parameter after it is the one
      // that matters here: an answer block's copy reads the ledger.
      'shell',
      this._answerText,
      running,
      undefined,
    )
    // WHERE THE TURN'S CHILDREN GO. Its own element, under the header, so the
    // children are addressable as a list and the header stays exactly one
    // row of the block whatever the turn grows underneath it.
    const children = document.createElement('div')
    children.className = 'cmd-children'
    el.appendChild(children)
    // At the TAIL: below the running command's live output, which is where
    // an answer about that command belongs (nocx-hp8p2.8).
    this._own(el, null)
    this._answerBlocks.push({ id, question, el })

    // The answer says it is being written, WHERE it will be written. The
    // header chip is in the corner a person checks; this is where they are
    // already looking, and an empty turn under a finished question is
    // indistinguishable from a product that did nothing. The ONE stand-in
    // (nocx-vnirv.1): gone the moment the first thing lands, and RETURNED
    // while a tool call is in flight and no prose is being written.
    children.appendChild(createWorkingIndicator(blockKindRules('ask').statusChips!.inProgress))

    // Captured here rather than read off `this` inside the returned handle:
    // the handle's methods are declared `this: void` and are called as bare
    // functions, so `this` is genuinely absent inside them. What they need is
    // named one seam at a time rather than aliased whole: an alias is a second
    // name for one receiver, which the lint refuses and which hides WHICH of
    // the manager's facts a closure actually reaches for.
    const mintId = (): number => this._nextId++
    const own = (el: HTMLElement): void => {
      this._owned.add(el)
    }
    /** Reserve THIS turn's seat for one announced `run` action — the seam the
     *  `run` tool's command block is seated through once its start is
     *  proved. The turn is read here, at the announcement, because that is
     *  the turn the announcement belongs to. */
    const reserveSeat = (actionEntryId: string): void => {
      this.reserveActionSeat(el.dataset.entryId ?? '', actionEntryId, children)
    }
    const dropSeats = (): void => {
      this._dropActionSeatsOf(el.dataset.entryId ?? '')
    }
    const store = this._snapshotStore
    const sessionName = this._sessionName
    const toolResult = this._toolResult
    const inspectStep = this._inspectStep
    const getContainer = this._getContainer
    const onSelect = (bid: number, sel: boolean): void => {
      if (sel) this._onBlockSelected(bid)
      else this._onBlockDeselected(bid)
    }
    // WHEN THE TURN STARTED. A turn takes time — the model thinks, the tools
    // run — and a person wants to know how long as much as they want to know
    // that `df` took 27ms (nocx-hoeq3). Measured on the RENDERER's clock,
    // from the question being submitted to the run terminalizing, which is
    // exactly how a command's duration is measured a few hundred lines up
    // (_cmdStartTime); a restored turn shows the store's own figure.
    const now = this._now
    const startedAt = now()
    // THE SAME TICKER A RUNNING COMMAND HAS, on this turn's own clock. A turn
    // takes minutes; the figure appeared only at close, which is the one
    // moment it is no longer needed (nocx-hoeq3, nocx-hf6ll). One owner of
    // the chip and one formatter — the manager's `_startTicker`, measured
    // from this block's start, not from the command's.
    const stopTicker = (): void => this._stopTicker(el)
    this._startTicker(el, startedAt)

    /** Put the stand-in at the END of the children — where the next thing the
     *  turn writes will land (nocx-vnirv.1). Appending an existing node moves
     *  it, so repeated calls both keep one marker and keep it at the tail.
     *  Shown for the whole turn while work is in flight. */
    const showTyping = (): void => {
      const indicator = children.querySelector(':scope > .cmd-answer-typing')
      if (indicator) {
        children.appendChild(indicator)
        return
      }
      children.appendChild(createWorkingIndicator(blockKindRules('ask').statusChips!.inProgress))
    }
    const hideTyping = (): void => {
      children.querySelector(':scope > .cmd-answer-typing')?.remove()
    }
    const stopWaiting = (): void => {
      const right = el.querySelector<HTMLElement>(':scope > .cmd-header .cmd-header-right')
      const waiting = right?.querySelector<HTMLElement>(':scope > .cmd-header-waiting')
      if (!right || !waiting) return
      // The separator the ticker placed BETWEEN the word and the elapsed time
      // goes with the word (nocx-hf6ll): once the first delta lands there is
      // no word in front of the figure, and a leading `·` would read as a
      // missing half of the group.
      const separator = waiting.nextElementSibling
      if (
        separator?.matches('.ui-meta__sep') &&
        separator.nextElementSibling?.matches('.ui-meta[data-column="duration"]')
      ) {
        separator.remove()
      }
      // The corner stops reporting work when the first answer delta lands.
      // The child marker has a different lifetime: it belongs to the whole
      // run and is removed only by close.
      waiting.remove()
    }

    /** The run of prose being written, and the STORE's id for it. */
    let prose: { body: AnswerBody; blockId: string | null } | null = null
    let reasoningNote: Disclosure | null = null
    let reasoningTail = ''
    let reasoningPreview: HTMLSpanElement | undefined
    let previewLine = ''
    let previewComplete = false
    const seenCalls = new Set<string>()
    const toolRows = new Map<string, HTMLElement>()
    const runningTools = new Set<string>()
    const endThinking = (): void => {
      reasoningNote = null
      reasoningTail = ''
      reasoningPreview = undefined
      previewLine = ''
      previewComplete = false
    }

    /** Finish the run of prose being written. The next chunk opens a new one,
     *  which is what a `text` child is: one run, its own seat. */
    const endProse = (): void => {
      if (!prose) return
      prose.body.finish()
      prose = null
    }

    /** The body the next chunk is written into — opening a new `text` child
     *  when the chunk names a block the open run is not.
     *
     *  The boundary is never decided here. The backend opens a `text` block
     *  on the first delta after a call and seals it when the next call
     *  arrives, and the id rides every delta; all this does is notice that
     *  the id changed (ADR-0040: while the cut was the renderer's, the live
     *  path and the restore each computed it and could drift). */
    const proseBody = (blockId: string | undefined): AnswerBody => {
      if (prose && (blockId === undefined || prose.blockId === blockId)) return prose.body
      endProse()
      const pid = mintId()
      const pel = createCommandBlock(
        'text',
        pid,
        '',
        '',
        '',
        '',
        null,
        null,
        // Printing text can neither run nor fail: a run of prose is born
        // finished, with no outcome of its own to state. It draws no header
        // at all, so nothing states one either.
        'settled',
        getContainer,
        onSelect,
        store,
        'shell',
      )
      if (blockId) pel.dataset.entryId = blockId
      const outputEl = document.createElement('div')
      // The class comes from the kind's rules — the wrap policy is owned
      // there, never a second copy (nocx-ex636).
      outputEl.className = blockKindRules('text').outputClass!
      outputEl.dataset.answerBody = ''
      pel.appendChild(outputEl)
      children.appendChild(pel)
      own(pel)
      showTyping()
      // The body is drawn by its ONE owner (answer-body.ts) — the same
      // function a RESTORED answer draws through, so a turn that comes back
      // after a restart is painted by the code that painted it live
      // (nocx-4em1z).
      const body = createAnswerBody(outputEl, {
        store,
        copy: copyToClipboard,
      })
      prose = { body, blockId: blockId ?? null }
      return body
    }

    const holdReaderPlace = this._holdReaderPlace
    const makeToolRow = (
      call: Pick<AnswerToolCall, 'tool' | 'args' | 'resource' | 'actionEntryId'> & {
        effect?: ToolCallEffect
      },
      outcome: ToolStepOutcome,
      summary?: AgentToolSummary,
    ): HTMLElement => {
      const row = createCommandBlock(
        'tool',
        mintId(),
        toolCallTitle(call, { sessionName }),
        '',
        '',
        '',
        null,
        null,
        'settled',
        getContainer,
        onSelect,
        store,
        'shell',
      )
      if (call.effect) row.dataset.effect = call.effect
      row.dataset.tool = call.tool
      const actionEntryId = call.actionEntryId
      if (actionEntryId) {
        row.dataset.entryId = actionEntryId
        toolRows.set(actionEntryId, row)
        if (toolResult && inspectStep) {
          enableToolInspection(row, call.args ?? {}, () => toolResult(actionEntryId), inspectStep)
        }
      }
      drawToolSummary(row, outcome, summary)
      own(row)
      return row
    }

    return {
      id,
      el,
      toolCall(call: AnswerToolCall): void {
        // An egress resume keeps the same action entry. Separate actions can
        // carry the same model ID. Embeddings without an entry use the model
        // ID when available.
        const actionEntryId = call.actionEntryId
        const callKey = actionEntryId
          ? `entry:${actionEntryId}`
          : call.callId && `call:${call.callId}`
        if (callKey && seenCalls.has(callKey)) return
        if (callKey) seenCalls.add(callKey)
        endThinking()
        // The run of prose above ends here whatever the call turns out to be:
        // the backend sealed its `text` block when this call arrived, and the
        // next delta names the next one.
        endProse()
        // No prose is being written while the call runs, so the stand-in
        // returns to the children — where the answer will continue — until
        // the next delta lands (nocx-vnirv.1). The corner keeps reporting
        // meanwhile: the waiting chip is removed only by a delta or a close.
        showTyping()
        if (call.opensBlock) {
          // THE BLOCK IS THE ACCOUNT OF THIS CALL (ADR-0040). The command is
          // submitted through the ordinary path; the turn reserves the seat
          // THIS action names, and the block takes it only when the
          // authenticated start proves it belongs to this submission and
          // this action (ALX-2838). No claim on "the next block that
          // opens": an unrelated command could take that seat, and a step
          // withdrawn before its start could adopt somebody else's block.
          reserveSeat(actionEntryId ?? '')
          return
        }
        const row = makeToolRow(call, actionEntryId ? 'running' : 'unknown')
        if (actionEntryId) runningTools.add(actionEntryId)
        children.appendChild(row)
        showTyping()
      },
      settleTool(actionEntryId, summary): boolean {
        const row = toolRows.get(actionEntryId)
        if (!row) return false
        if (runningTools.delete(actionEntryId)) drawToolSummary(row, summary.outcome, summary)
        return true
      },
      hasRunningTools: () => runningTools.size > 0,
      finishTools(caused = []): void {
        if (!el.parentElement) return
        const repair = (): void => {
          const positioned = new Map<string, HTMLElement>()
          for (const child of Array.from(children.children)) {
            if (child instanceof HTMLElement && child.dataset.entryId) {
              positioned.set(child.dataset.entryId, child)
            }
          }
          // Walk the ledger order backwards so a recovered row can use the
          // next known sibling as its anchor. Keep existing nodes in place.
          let anchor: ChildNode | null = children.firstChild
          for (const cause of caused) {
            const child = positioned.get(cause.entryId)
            if (child) anchor = child.nextSibling
          }
          for (let index = caused.length - 1; index >= 0; index--) {
            const cause = caused[index]
            const child = positioned.get(cause.entryId)
            if (child) anchor = child
            if (cause.kind !== 'action' || cause.opensBlock) continue
            const summary = cause.summary ?? undefined
            if (child) {
              if (runningTools.delete(cause.entryId)) {
                drawToolSummary(child, summary?.outcome ?? 'unknown', summary)
              }
              continue
            }
            const recovered = makeToolRow(
              {
                tool: cause.intent,
                effect: cause.effect ?? undefined,
                actionEntryId: cause.entryId,
                args: cause.args ?? undefined,
                resource: cause.resource ?? undefined,
              },
              summary?.outcome ?? 'unknown',
              summary,
            )
            children.insertBefore(recovered, anchor)
            anchor = recovered
          }
          for (const actionEntryId of runningTools) {
            const row = toolRows.get(actionEntryId)
            if (row) drawToolSummary(row, 'unknown')
          }
          runningTools.clear()
        }
        if (holdReaderPlace) holdReaderPlace(repair)
        else repair()
      },
      notice(state: BlockNoticeState): BlockNotice {
        // The same seat rule a tool call follows: the backend's run of prose
        // is closed here, so what the model writes next opens its own run
        // under this line instead of growing the one above it.
        endProse()
        endThinking()
        const drawn = new BlockNotice(state)
        children.appendChild(drawn.root)
        own(drawn.root)
        // The turn is still in flight — the answer resumes after the person
        // decides — so the stand-in returns to the tail, where the next
        // thing written will land.
        showTyping()
        return drawn
      },
      steer(text: string, state: PersonMessageState = 'steered'): PersonMessage {
        endProse()
        endThinking()
        const drawn = new PersonMessage(text, personMessageLabels(), state)
        if (text !== '') {
          children.appendChild(drawn.root)
          own(drawn.root)
          showTyping()
        }
        return drawn
      },
      reasoning(text: string): void {
        if (text === '') return
        let chunk = reasoningTail + text
        if (!reasoningNote) chunk = chunk.replace(/^(?:[^\S\r\n]*\r?\n)+/, '')
        if (!reasoningNote && chunk.trim() === '') {
          reasoningTail = chunk
          return
        }
        // Hold the last line break and any empty lines until visible text
        // follows. A fragment boundary discards only the blank lines.
        const tail = /(?:\r?\n[^\S\r\n]*)+$/.exec(chunk)
        reasoningTail = tail?.[0] ?? ''
        if (tail) chunk = chunk.slice(0, tail.index)
        if (!reasoningNote) {
          // Open or shut as the setting says at the moment the model starts
          // thinking (nocx-y9e88). A note built while the setting was off and
          // then switched on is caught by the applier, which walks what is
          // already on screen — this is the other half of the same rule.
          reasoningNote = createDisclosure({
            kind: 'reasoning',
            summary: t('scrollback.disclosure.reasoning', 'Thinking'),
            expanded: reasoningStartsExpanded(),
          })
          if (inspectStep) {
            const note = reasoningNote
            const trigger = stepTrigger(
              {
                kind: 'thinking',
                owner: note.el,
                title: () => t('scrollback.disclosure.reasoning', 'Thinking'),
                facts: () => ({ body: note.body.textContent ?? '' }),
              },
              inspectStep,
              '',
            )
            reasoningPreview = document.createElement('span')
            reasoningPreview.className = 'cmd-step-preview'
            trigger.append(reasoningPreview)
            note.summary.replaceChildren(trigger)
          }
          // INTO THE OPEN RUN OF PROSE when there is one, so the note lands
          // where it arrived: the same run goes on being written below it,
          // and a note parked outside the block would claim a position the
          // text then wrote past. With no run open it is a child of the turn,
          // which is where a model that thinks before it speaks belongs.
          if (prose) prose.body.insert(reasoningNote.el)
          else children.appendChild(reasoningNote.el)
        }
        reasoningNote.append(chunk)
        // THE ROW SHOWS THE FIRST LINE, WHOLE, AND LETS CSS CUT IT (nocx-gqsk9).
        // It used to be cut here at 96 characters with no ellipsis, in the
        // middle of a word, so a person read `showing liter` and could not
        // tell that anything was missing. A JS cut cannot know how wide the
        // row is; the stylesheet can. The accumulated line is kept in a
        // closure rather than read back out of the text node, because a long
        // unbroken thought arrives in many chunks and reading the DOM per
        // chunk would copy the whole line each time.
        if (reasoningPreview && !previewComplete) {
          const lineEnd = chunk.indexOf('\n')
          previewLine += lineEnd < 0 ? chunk : chunk.slice(0, lineEnd)
          reasoningPreview.textContent = previewLine
          // The preview is one line: once the model's own line break arrives,
          // the rest belongs to the body and not to the row.
          previewComplete = lineEnd >= 0
        }
        showTyping()
      },
      append(text: string, blockId?: string): void {
        if (text === '') return
        endThinking()
        stopWaiting()
        proseBody(blockId).append(text)
        showTyping()
      },
      close(
        status: 'success' | 'failure' | 'cancelled',
        error?: string,
        model?: string,
        usage?: AgentUsage,
      ): void {
        el.dataset.turnState = status
        el.dispatchEvent(new Event('nocx:block-settled'))
        // The turn is over: its timer stops BEFORE anything repaints the
        // header, or the settled figure would race a tick and duplicate.
        stopTicker()
        stopWaiting()
        endProse()
        endThinking()
        hideTyping()
        // A `run` that was announced and never reached a command must not
        // adopt somebody else's block later: the seats die with the turn.
        dropSeats()
        // The header's right-hand group and the block's outcome, from its
        // ONE owner (nocx-hoeq3, nocx-9bpeq.6): how long the turn took and
        // how it ended, as the ask kind's rules say them. One header now, so
        // the outcome lands where the question is and nowhere else.
        settleBlockOutcome(el, 'ask', now() - startedAt, { status, exitCode: null })
        // The model that answered, on the answer itself (nocx-e6kn2): the
        // person must be able to tell which model answered without going to
        // look it up. The value is the ask result's pinned model — this run's
        // fact, never a re-derivation. Last among the children, because it is
        // a caption on the whole turn rather than a piece of it.
        //
        // THE FAILURE COMES FIRST, THE FOOTER LAST (nocx-gqsk9 / ADR-0040's
        // ordering rule). It used to be the other way round: the token counts
        // sat above a bare paragraph, so a person read `11470 input · 105
        // output · 0 from cache` and then a wall of reason with nothing
        // between them. The reason is the turn's most important sentence and
        // the footer is a caption on the whole run, so the caption belongs
        // under it.
        if (error) {
          const notice = new BlockNotice({
            tone: 'danger',
            title: t('scrollback.turn.failed', 'The turn failed'),
            icon: iconElement(AlertTriangleIcon),
            text: error,
          })
          children.appendChild(notice.root)
          own(notice.root)
        }
        appendAgentFacts(children, status === 'success' ? model : undefined, usage)
      },
    }
  }

  /** Close every body-level menu this manager owns before its pane hides. */
  closeOverflowMenus(): void {
    for (const block of this._owned) overflowMenuClosers.get(block)?.()
  }

  clearAll(): void {
    // Out of any block first: removing the element it is inside would take the
    // terminal's own surface with it (ADR-3kqrem7v).
    this.releaseLiveRegion()
    this._stepFrame = null
    this.closeOverflowMenus()
    this._stopTicker()
    this._awaitingClose.clear()
    this._closedEarly.clear()
    this._pendingStoredRows.clear()
    this._pendingOutputAnchors.clear()
    this._actionSeats.clear()
    this._deferredStoredPaint = new WeakMap()
    this._clearCommandIndicator()
    // ONE list, because there is one owner: whatever this manager put in
    // the container comes out, whether it was a live block, an answer or a
    // restored one under its boundary (nocx-0zb1m).
    const removed = [...this._owned]
    for (const rec of this._blocks) rec.header?.remove()
    for (const el of removed) el.remove()
    this._owned.clear()
    this._refreshFirstEntry()
    this._onBlocksRemoved?.(removed)
    this._blocks = []
    this._answerBlocks = []
    this._runningBlock = null
    this._cmdStartTime = null
    this._selectedBlockId = null
    this._attemptId = null
  }

  /**
   * Apply a backend-sighted clear boundary (nocx-2v80t.3.17): the program
   * erased the display and its saved lines. Removes every block this
   * manager owns — live, frozen or restored, and the "Previous session"
   * boundary that labels the restored past — except the one whose
   * `data-entry-id` is keepEntryId: the interval the erase happened inside,
   * almost always the `clear` command's own block, which stays open and
   * keeps receiving its own rows exactly as before. Null means no interval
   * was open at the sighting (a plain scrollback, or between commands), and
   * this is exactly clearAll() — as is a keepEntryId this manager does not
   * currently own, which can only mean the block already left by some other
   * path before this notification arrived.
   *
   * The record itself is never touched here (nocx-zg3k3.10.3's owner
   * decision: the record never deletes, clear bounds what is shown). The
   * backend already recorded a cursor a reader applies; this is the LIVE
   * half of that fact — the DOM this manager owns, never the store.
   */
  applyClearBoundary(keepEntryId: string | null): void {
    const keep = keepEntryId
      ? [...this._owned].find((el) => el.dataset.entryId === keepEntryId)
      : undefined
    if (!keep) {
      this.clearAll()
      return
    }
    const keepingRunning = this._runningBlock !== null && this._runningBlock.el === keep
    // The same rule as clearAll's: the region must not go with a block that is
    // being removed — unless that block is the one being KEPT, which then keeps
    // holding its own body.
    const host = this._liveContainer.parentElement
    if (
      host !== null &&
      host !== this._scrollbackInner &&
      keep?.contains(this._liveContainer) !== true
    ) {
      this.releaseLiveRegion()
    }
    this.closeOverflowMenus()
    if (!keepingRunning) {
      // Every ticker is stopped one by one below, except the block that was
      // KEPT — clearing the whole map here stopped the kept turn's timer for
      // good, and it is a turn whose figure a person is watching.
      this._clearCommandIndicator()
    }
    for (const [id, waiting] of [...this._awaitingClose]) {
      if (waiting.rec.el !== keep) this._awaitingClose.delete(id)
    }
    for (const id of [...this._pendingStoredRows.keys()]) {
      if (id !== keepEntryId) this._pendingStoredRows.delete(id)
    }
    for (const rec of this._blocks) {
      if (rec.el !== keep) rec.header?.remove()
    }
    const removed: HTMLElement[] = []
    for (const el of [...this._owned]) {
      if (el === keep) continue
      el.remove()
      this._owned.delete(el)
      removed.push(el)
    }
    // A block that leaves the screen stops costing a timer of its own; the
    // one that was KEPT goes on ticking, whichever kind it is.
    for (const el of [...this._tickers.keys()]) {
      if (el !== keep) this._stopTicker(el)
    }
    this._refreshFirstEntry()
    this._onBlocksRemoved?.(removed)
    this._blocks = this._blocks.filter((b) => b.el === keep)
    this._answerBlocks = this._answerBlocks.filter((b) => b.el === keep)
    if (!keepingRunning) {
      this._runningBlock = null
      this._cmdStartTime = null
      this._attemptId = null
    }
    if (this._selectedBlockId !== null) {
      const stillThere =
        this._blocks.some((b) => b.id === this._selectedBlockId) ||
        this._answerBlocks.some((b) => b.id === this._selectedBlockId)
      if (!stillThere) this._selectedBlockId = null
    }
  }

  dispose(): void {
    this._disposeStepLabels?.()
    this._stepOutputListeners.clear()
    this._stepFrame = null
    this.clearAll()
    // The cell-fit probe leaves with the blocks: `_own()` is the only way into
    // `.scrollback-inner`, and `clearAll()` removes only what it owns, so a probe
    // left behind would be a stray direct child for good.
    // Only when THIS manager created its own instance (BlockManagerOpts.
    // appVisibility absent): a caller-supplied one — the application's
    // shared instance (sidebar.tsx) — outlives any one manager and is not
    // this manager's to tear down.
    if (this._ownsAppVisibility) this._appVisibility.destroy()
  }
}
