import { stepTrigger, type StepInspection } from './scrollback/step-inspection'
// ═══════════════════════════════════════════════════════════════════════════
// TerminalContent — all terminal machinery behind the PaneContent seam.
// Extracted from Tab so the chrome layer never touches a session or renderer.
// ═══════════════════════════════════════════════════════════════════════════

import type { IntegrationMethod } from './host-key-dialog'
import { LifecycleClient } from './lifecycle/client'
import type { LifecycleSubmitAttemptParams } from './lifecycle/client'
import type { LifecycleSubmitAttempt } from './generated/lifecycle.submitAttempt'
import type { LedgerBind } from './generated/ledger.bind'
import {
  LifecycleKernel,
  shouldShowEditor,
  freezeBlock as kernelFreezeBlock,
  type ExecutionAttempt,
  type LifecycleState,
} from './lifecycle/state'
import { LifecycleProjections } from './lifecycle/projections'
import type { UnattributedCommand } from './lifecycle/projections'
import { CommandEditor } from './editor'
import { attemptBlockMs } from './scrollback/blocks'
import { machineName, remoteMachineName } from './machine-name'
import { shellExtensions } from './shell-highlight'
import { RecallOverlay, queryLedgerHistory, withSessionText, type RecallQuery } from './recall'
import { CompletionController } from './suggest/controller'
import { createShellProviders } from './suggest/providers'
import { CompletionDropdown } from './ui/completion-dropdown'
import type { FsComplete } from './generated/fs.complete'
import type { ShellComplete } from './generated/shell.complete'
import { CommandSnapshotStore } from './command-snapshot'
import type { ShellCommandNames } from './generated/shell.commandNames'
import {
  ShellInputTarget,
  createRegistry,
  type InputTarget,
  type InputTargetRegistry,
} from './input-target'
import { IntentInput, type SessionIntent } from './intent-input'
import { insideLiveRegion } from './live-region'
import { AgentInputTarget } from './agent-ask'
import { TargetState, queryTargetHistory } from './target-state'
import { AgentRecordsClient } from './agent-records-client'
import { AgentClient } from './agent'
import { AgentReadiness, modelChipState } from './agent-readiness'
import { onAiConfigChanged } from './ai-config'
import {
  MAX_RUN_OUTPUT_WINDOW_CHARS,
  type AgentRunCompletion,
  type RunRequestOrigin,
} from './run-command'
import {
  TargetIndicator,
  grantBlockFromElement,
  grantBlockFromSelection,
  type GrantBlock,
} from './ask-entry'
import { GrantController } from './grant'
import { createMarkAffordance, type MarkAffordance } from './mark-affordance'
import {
  submitCommand,
  planSubmit,
  planSubmitSync,
  isSubmitFailure,
  type SubmitPlan,
} from './submit'
import { secretChipExtension } from './secret-chip'
import { secretCandidateExtension } from './secret-candidate'
import { unresolvedRedactionField } from './unresolved-redactions'
import { PromptVaultController } from './prompt-vault'
import {
  isSudoPasswordControl,
  mountSudoPasswordCard,
  type SudoPasswordTarget,
} from './sudo-password-card'
import { VaultClient } from './vault-client'
import { showToast, type ToastLevel } from './ui/toast'
import { subscribeSignalUndelivered, undeliveredNotice } from './session-signal-undelivered'
import type { SessionSignalUndelivered } from './generated/session.signalUndelivered'
import type { SessionIntegrationChanged } from './generated/session.integrationChanged'
import type { SessionToolSurfaceChanged } from './generated/session.toolSurfaceChanged'
import type { DriverState, PaneChild } from './pane-observation'
import type { SessionSignal } from './generated/session.signal'
import {
  INTEGRATION_STARTING_MESSAGE,
  IntegrationSilenceStore,
  integrationMessage,
  isAwaitingIntegration,
  isDegraded,
  safeSilenceStorage,
  subscribeIntegrationChanged,
  subscribeToolSurfaceChanged,
  type OutputRecordingSource,
} from './integration/status'
import { mountIntegrationNotice } from './integration/notice'
import { mountPaneWaiting } from './pane-waiting'
import { mountToolSurfaceNotice } from './tool-surface-notice'
import {
  mountPublishNotice,
  subscribePublishFailed,
  type PublishFailureReason,
  type PublishNoticeHandle,
} from './publish-notice'
import type { SessionPublishFailed } from './generated/session.publishFailed'
import type { SessionEffect } from './generated/session.effect'
import type { LedgerReconciled } from './generated/ledger.reconciled'
import { mountUnreconciledNotice, type UnreconciledCause } from './unreconciled-notice'
import { mountConnectionMark, type ConnectionMark } from './connection-mark'
import {
  mountSessionInventoryOffer,
  type SessionInventoryOfferHandle,
} from './session-inventory-offer'
import { mountOpeningCard, type OpeningCardHandle, type OpeningCardState } from './opening-card'
import {
  isLocalNetworkUnreachable,
  LocalNetworkWaitCancelled,
  retryLocalNetworkOpen,
} from './local-network-wait'
import { mountPaneErrorCard, type PaneErrorCardHandle } from './pane-error-card'
import type { WakeObservation } from './wake-report'
import { connectionWarning, type ConnectionCondition } from './connection-condition'
import { ConnectionClient } from './connection/connection-client'
import type { PaneConnection } from './generated/pane.connection'
import type { LiveSession } from './generated/sessions.live'
import { ConnectionStore } from './connection/connection-store'
import {
  mountConnectionHead,
  plainReason,
  type ConnectionHeadHandle,
} from './connection/connection-head'
import { helperAxis, savedProfileId } from './connection/helper-axis'
import type { SessionHomeSource } from './where/session-home'
import type { BranchSource, BranchRequest } from './where/branch-source'
import { connectionLabel, nameRepeatsHost } from './connection-label'

/** What a pane reads when nothing supplied the recording seam: the fact is
 *  unknown and stays unknown, so the card says nothing about this session's
 *  output. Deliberately not 'not-recorded' — a missing wire is not evidence
 *  that the store is off, and claiming a loss the person is not suffering is
 *  the same defect as hiding one. */
const RECORDING_UNKNOWN: OutputRecordingSource = {
  outputRecording: () => 'unknown',
  subscribe: () => () => {},
}
import { BlockReceipt } from './ui/block-receipt'
import type { BlockNoticeState } from './ui/block-notice'
import type { Capture, HistoryRecorded, Redaction } from './generated/history.recorded'
import {
  blockOutputText,
  blockCommandText,
  renderRecordedCommand,
  enableToolInspection,
  placeCommandStep,
  drawToolSummary,
  setBlockWhere,
  blockScreenAnchor,
  type BlockScreenAnchor,
} from './scrollback/blocks'
import { KIND_LABELS } from './secret-kind'
import { NATIVE_RESTORE_COMMAND } from './native-mode'
import { typedSSHPlan, type TypedSSHPlan } from './ssh-transition'
import type { OpenTypedPlain } from './generated/open.typedPlain'
import { shouldCopy, type ClipboardAccess, type ClipboardGate } from './clipboard'
import { attachTerminalLinks, type TerminalLinksHandle } from './terminal-links'
import type { ClipboardBanner } from './banner'
import { ScrollbackController } from './scrollback/controller'
import { LiveHistorySurface } from './scrollback/live-history'
import { openBlockMenuAt } from './scrollback/blocks'
import type {
  AnswerBlockHandle,
  AnswerToolCall,
  BlockRecord,
  RunningBlockActions,
} from './scrollback/blocks'
import {
  CommandLedger,
  type CommandAuthor,
  type CommandRecord,
  type CommandStatus,
} from './command-ledger'
import { queryHistory, subscribeHistoryRecorded } from './history-client'
import {
  answerTextForEntry,
  answerTextForTurn,
  arrangedByCause,
  blockRowsForEntry,
  blockRowsForEntryWithMetadata,
  blockRowsMetadataForEntry,
  blocksForPane,
  BLOCK_ROWS_PAGE,
  LAZY_BLOCK_ROWS,
  ledgerEntryExists,
  restoredBody,
  toolResultForEntry,
  type BlockRowsMetadata,
  type BlockRowsRead,
} from './restore-client'
import { restoredBlock, restoredPersonMessage, restoredTurn } from './scrollback/restored-block'
import {
  blockColumnsOf,
  loadedRowRanges,
  retainedOutputRanges,
  mergeStoredBlockRows,
  missingRowRanges,
  nextPageForRows,
  paintStoredRows,
  streamRowAtVisualOffset,
  repaintStoredRows,
  storedBlockRowsText,
  type StoredBlockRows,
  type StoredBlocksRange,
} from './scrollback/block-rows'
import { recordStoredBlock } from './scrollback/cell-drift'
import { toolCallTitle } from './scrollback/tool-call-title'
import { TailFollow } from './scrollback/tail-follow'
import { fromITheme, type TerminalSnapshot } from './scrollback/serializer'
import { getCurrentTheme, subscribeThemeChanges } from './renderers/theme-adapter'
import { subscribeTerminalFontChanges } from './terminal-font'
import { log, logDecision, isDecisionTracing } from './log'
import type { BlockClosed } from './generated/block.closed'
import type { Exit as SessionExit } from './generated/exit'
import {
  SessionNotAttachedError,
  type WSClient,
  type SessionHandle,
  type OpenAnchor,
  type OpenResult,
  type SessionSize,
} from './ipc'
import type { PendingCallView } from './dispatcher'
import { showConfirm } from './ui/dialog'
import { createFilesPanelServices } from './files/files-client'
import { attachTerminalDrop, TERMINAL_DROP_TARGET } from './files/terminal-drop'
import { uploadSurfaceFor } from './files/upload-surface'
import { hasOpenOverlays } from './ui/overlay/stack'
import { isSnippetChord } from './snippets/chord'
import type { SnippetProviderDeps } from './snippets/snippet-provider'
import {
  BasePaneContent,
  type PaneHost,
  type ContentViewport,
  type ActiveOrigin,
} from './pane-content'
import { type CapturedFrame } from './frame/types'
import { captureAcceptedScreen } from './frame/from-session-frame'
import { CaptureAbortedError } from './frame/errors'
import { createCapturedFrameView, createFreezeMarker } from './frame/display'
import { type ProfileClient } from './profiles'
import { isOutcomeUnknownAnswer, RpcError, TransportUnavailableError } from './dispatcher'
import { NotifyClient } from './notify-client'
import { render } from 'solid-js/web'
import { createComponent, createSignal, type Setter } from 'solid-js'
import { ContextMenu } from './ui/context-menu'
import { ResizeHandle } from './ui/resize-handle'
import { createIconButton } from './ui/icon-button-element'
import { createButton } from './ui/button-element'
import { createMeta } from './ui/meta'
import { createSpinner } from './ui/spinner-element'
import { AlertTriangleIcon, CloseIcon, CopyIcon, iconElement } from './ui/icons'
import { StatusDot } from './ui/status-dot'
import { createPaneContext, updatePaneContext, type PaneContextFacts } from './ui/pane-context'
import { cwdLabel, homeRelation } from './cwd-label'
import { secretReference } from './secret-reference'
import { hasSecretReference } from './snippets/resolve'
import { DomainEnvironmentProjection } from './lifecycle/domain-environment'
import {
  deriveActions,
  fallsToConventionalGrid,
  shellStateFromLifecycle,
  type ShellState,
  type InputPresentation,
  type HostMode,
} from './capability'
import { createCellModel, snapshotRowText, type CellModel, type ScreenSnapshot } from './cell-model'
import type { SessionFrame } from './generated/session.frame'
import { createCellPainter, metricOf, type CellPainter } from './painter/painter'
import { createMapping } from './painter/mapping'
import { installLiveSelectionGesture, type LiveSelectionGesture } from './painter/selection-gesture'
import { createCellFit, type CellFit } from './scrollback/cell-fit'
import { devicePxToCssPx, displayDpr } from './painter/committed-metric'
import { measureNaturalAdvance, measureNaturalLineHeight } from './scrollback/cell-metric'
import { gridRows } from './scrollback/cell-metric'
import { t, tPlural } from './i18n/locale-model'
import { blockReceiptLabels, completionDropdownLabels, confirmLabels } from './i18n/kit-labels'

// ── The pane's screen-plane test seam (nocx-zg3k3.2.8) ─────────────────────
// An e2e spec reads the ACTIVE pane's cell model through
// window.__nocxPaneScreen() — never DOM text, which is not frame authority.
// surface, and never the model object itself, which the pane owns. The
// registry maps session id → reader; the hook resolves "active" by the one
// class the layout chain owns (.pane.active) together with the session id
// the pane already publishes (data-session-id), so activity has a single
// derivation everywhere. Read-only: it mounts nothing, mutates nothing and
// is installed once, on the first pane that binds a session.

/** What the seam answers for the active pane: the model's installed
 *  revision and each row's text (cells joined), or nulls when the pane has
 *  no frame yet. */
export interface PaneScreenReading {
  revision: number | null
  rows: string[]
  /** The frame's committed geometry — the per-cell metric the client's own
   *  pixel-to-cell mapping reads. Null while no revision is installed. */
  geometry: {
    cols: number
    rows: number
    cellWidthPx: number
    cellHeightPx: number
  } | null
  /** What THIS client last reported for this session, or null before its
   *  first send. The e2e compares the frame's committed metric against the
   *  decode of the report that produced it (nocx-zg3k3.2.9). */
  reported: SessionSize | null
}

const paneScreenReaders = new Map<string, () => PaneScreenReading>()
const paneScreenMappings = new Map<string, () => ReturnType<typeof createMapping> | null>()

function readActivePaneScreen(): PaneScreenReading | null {
  const pane = document.querySelector('.pane.active[data-session-id]')
  if (!(pane instanceof HTMLElement)) return null
  const sessionId = pane.getAttribute('data-session-id')
  if (sessionId === null) return null
  const read = paneScreenReaders.get(sessionId)
  return read ? read() : null
}

function readActivePaneCellToPixel(col: number, row: number): { x: number; y: number } | null {
  const pane = document.querySelector('.pane.active[data-session-id]')
  if (!(pane instanceof HTMLElement)) return null
  const sessionId = pane.getAttribute('data-session-id')
  if (sessionId === null) return null
  return paneScreenMappings.get(sessionId)?.()?.cellToPixel(col, row) ?? null
}

function installPaneScreenSeam(): void {
  const host = window as unknown as {
    __nocxPaneScreen?: () => PaneScreenReading | null
    __nocxPaneCellToPixel?: (col: number, row: number) => { x: number; y: number } | null
    __nocxRendererRetainedObjects?: () => { panes: number; terminalContents: number }
  }
  if (!host.__nocxPaneScreen) host.__nocxPaneScreen = readActivePaneScreen
  if (!host.__nocxPaneCellToPixel) host.__nocxPaneCellToPixel = readActivePaneCellToPixel
  if (!host.__nocxRendererRetainedObjects) {
    host.__nocxRendererRetainedObjects = () => ({
      panes: document.querySelectorAll('.pane').length,
      terminalContents: paneScreenMappings.size,
    })
  }
}

/** Flatten one model snapshot to the seam's reading, beside what this
 *  window last reported. A model with no installed revision reads as
 *  nulls, never as an empty lie. */
function readPaneScreen(model: CellModel, reported: SessionSize | null): PaneScreenReading {
  const snapshot = model.current()
  if (snapshot === null) return { revision: null, rows: [], geometry: null, reported }
  return {
    revision: snapshot.revision,
    rows: snapshot.rows.map((row) => row.cells.map((cell) => cell.grapheme).join('')),
    geometry: {
      cols: snapshot.geometry.cols,
      rows: snapshot.geometry.rows,
      cellWidthPx: snapshot.geometry.cellWidthPx,
      cellHeightPx: snapshot.geometry.cellHeightPx,
    },
    reported,
  }
}

/** The text of a whole snapshot, row by row, through the model's own row
 *  reader. Two snapshots with equal text show a person the same screen,
 *  whatever their revisions. */
function screenText(snapshot: ScreenSnapshot): string {
  return snapshot.rows.map((row) => snapshotRowText(snapshot, row.index) ?? '').join('\n')
}

// How long the grid must hold still before the PTY is told about it.
/** The assistant's floor when the seam is dragged down: a question and one
 *  line of answer still have to be readable, or the drag has hidden the
 *  surface rather than resized it. */
const MIN_SUMMON_ANSWERS_PX = 96

/** The band of the program's screen a drag may never take. The surface is
 *  "ask ABOUT a full-screen program WITHOUT leaving it", so the program stays
 *  on the pane at every position of the seam. */
const MIN_SUMMON_SCREEN_PX = 96

/** Where the seam starts before anything has been measured — the jsdom case,
 *  and the first paint of a stack whose box the browser has not laid out yet.
 *  In a real pane the stylesheet's own box is measured instead. */
const DEFAULT_SUMMON_ANSWERS_PX = 320

/** How tall the assistant may be dragged: the space the stack has, less the
 *  band the program keeps. An unmeasured pane (jsdom, a first paint) falls
 *  back to the window rather than to zero — a ceiling of zero would report
 *  the seam as immovable when it is only unmeasured. */
function summonAnswersCeiling(pane: HTMLElement): number {
  const available = pane.getBoundingClientRect().height || window.innerHeight
  return Math.max(MIN_SUMMON_ANSWERS_PX, available - MIN_SUMMON_SCREEN_PX)
}

const RESIZE_SETTLE_MS = 80

/**
 * The submit grace (ADR-tqjt5rkk, `nocx-j9v81`): 40 ms, the owner's number,
 * measured from Warp by the block time it prints (2026-11-08 — a 0.028 s block
 * keeps its editor, a 0.052 s block hides it, so the threshold sits between 28
 * and 52).
 *
 * It governs the composer's departure on BOTH sides of the completion, and the
 * two uses are the same 40 ms:
 *
 *   - a command that has reported no completion 40 ms after the submit, on
 *     this renderer's clock, takes the box down then. A command still running
 *     is what the owner wants the box gone for, and no fact is needed to know
 *     it has not finished;
 *   - a completion that arrives BEFORE that deadline decides on the block's
 *     own length — `completedAt` minus `startedAt`, the interval the block's
 *     header prints — so a quick command, whose completion lands in time,
 *     keeps its composer and a command that outlived the grace leaves at the
 *     completion.
 *
 * A shell submit gives the keyboard to the program at once (ADR-0004 §1, and
 * the hand-off releases it synchronously), so what waits is only the paint.
 *
 * Exported so the tests pin the decision: a block one millisecond under the
 * grace keeps the box, the grace itself takes it down.
 */
export const SUBMIT_GRACE_MS = 40

/**
 * How long a composer that STAYED waits for the prompt that ends the command
 * (ADR-tqjt5rkk, `nocx-j9v81`).
 *
 * A completion under the grace keeps the box where it is, and the prompt mark —
 * a few milliseconds behind the completion — is what hands the keyboard back.
 * That mark can be lost, and then nothing would ever take down a box that owns
 * nobody's keys, so this bounds that wait. It is a bound on a missing fact, not
 * a measurement: well above the delivery tail a healthy machine shows, and
 * short enough that a broken lane does not leave an empty composer on screen.
 * No test asserts the number; the tests assert the behaviour it protects.
 */
export const PROMPT_BACKSTOP_MS = 250

/**
/**
 * How long a submit waits for the grid it will run at to APPLY before its
 * bytes go out (nocx-evj4b.1.9).
 *
 * A stall guard, not a working budget: the receipt is one control-plane round
 * trip on a socket that is already open, and every observed one is far inside
 * this. It exists because the wait is a *submit*: a receipt that never came —
 * a backend that stopped answering, a frame lost in a reconnect — must not
 * leave a person unable to run a command. On expiry the bytes go out at the
 * size the pty has, which is what happened before the wait existed.
 */
const SUBMIT_GRID_DEADLINE_MS = 1_000

/**
 * How long output is treated as the shell's answer to a resize rather than as
 * unread activity.
 *
 * Generous on purpose. Getting it wrong in one direction lights an indicator
 * that lies about a tab; getting it wrong in the other costs one missed
 * indicator on a tab the user resized a moment ago and is therefore watching.
 * Those are not symmetric.
 */
const RESIZE_ECHO_MS = 400

/**
 * How long a session that never draws an OSC 133 prompt is still treated as
 * opening.
 *
 * The exact signal is the prompt marker: the shell has finished starting and
 * is waiting on a person, which is precisely when the tab's output stops
 * being the tab's own start (PaneHost.contentSettled). Not every session
 * emits one — a raw destination, an ssh host with no integration, a pane
 * launched straight into a program — and for those there is no event to
 * wait for, only this backstop. Erring long costs one missed indicator on a
 * tab three seconds old; erring short is what put the mark on every tab
 * after a reload.
 */
const SETTLE_BACKSTOP_MS = 3000

/**
 * A Ctrl-C on the data plane: ETX, which the line discipline turns into
 * SIGINT for the foreground group while ISIG is set, and which the shell's
 * own line editor reads as "discard the line I am on".
 *
 * One byte, one spelling. It is named here because the renderer now decides
 * about it — whether a submission still in flight is cancelled by it
 * (nocx-xn63t.6.12) — and a literal '\x03' at that decision point would be
 * the second spelling of the same key.
 */
/** The interrupt, as the person presses it (nocx-zg3k3.3.1): the payload the
 *  input element produces for Ctrl-C, matching the runtime's own spelling of
 *  that key (internal/sessionruntime/intent.go's keyNames, "ctrl" prefix).
 *  What the key then means — SIGINT at a shell, a byte for a program in raw
 *  mode — is the runtime's decision, and this is only the identity of the key
 *  the held window watches for. */
const INTERRUPT_KEY = 'Ctrl+c'

/**
 * Whether a settle call failed because the backend no longer holds the
 * capture — it was destroyed by the tab closing, the vault sealing, the
 * transport dropping, or the record that carried it failing.
 *
 * The distinction matters at the surface: this one can never succeed, so
 * the row goes and the receipt says the offer is gone. Every other failure
 * is worth another press.
 */
function isCaptureGone(err: unknown): boolean {
  return err instanceof RpcError && (err.code === -32010 || err.code === -32011)
}

/** Host key evidence from a failed open, mirroring the connections.test
 *  hostKey shape. The renderer echoes host+key back to
 *  connections.trustHostKey to accept. */
export interface HostKeyErrorEvidence {
  host: string
  knownHostsHost: string
  algorithm: string
  fingerprint: string
  storedFingerprint?: string
  key: string
  changed: boolean
}

function hostKeyEvidenceFromOpenError(err: unknown): HostKeyErrorEvidence | null {
  if (!(err instanceof RpcError)) return null
  const data: unknown = err.data
  if (
    !data ||
    typeof data !== 'object' ||
    !('host' in data) ||
    typeof data.host !== 'string' ||
    !('knownHostsHost' in data) ||
    typeof data.knownHostsHost !== 'string' ||
    !('changed' in data) ||
    typeof data.changed !== 'boolean' ||
    !('algorithm' in data) ||
    typeof data.algorithm !== 'string' ||
    !('fingerprint' in data) ||
    typeof data.fingerprint !== 'string' ||
    !('key' in data) ||
    typeof data.key !== 'string'
  ) {
    return null
  }
  return {
    host: data.host,
    knownHostsHost: data.knownHostsHost,
    changed: data.changed,
    algorithm: data.algorithm,
    fingerprint: data.fingerprint,
    storedFingerprint:
      'storedFingerprint' in data && typeof data.storedFingerprint === 'string'
        ? data.storedFingerprint
        : undefined,
    key: data.key,
  }
}

/** The connect-time helper ask (ADR-0068, owner's decision 2026-09-16):
 *  an auto connection whose destination has no consent record is asked
 *  before the open proceeds. hostKey is present only when the SAME dial
 *  also discovered the key is unknown or changed — one dialog carries both
 *  questions rather than raising two in sequence. Mirrors the backend's
 *  open.helperConsent.schema.json exactly. */
export interface HelperConsentAskEvidence {
  host: string
  fingerprint: string
  /** The saved connection the open named; absent for a typed ssh. The ask's
   *  dialog chooses where the answer can be changed later from this field —
   *  the question's own data, never a guess from renderer state. */
  profileId?: string
  hostKey: HostKeyErrorEvidence | null
}

/** What the connect-time ask resolved to. `note` is present when the backend
 *  answered with the method but could not write the host's record: the answer
 *  stands for this open — the retried open uses it and does not ask again —
 *  and the sentence says it will not be remembered after a restart. It is
 *  carried here rather than shown as a toast because the head is where a
 *  statement about a pane's host belongs, and a toast fades whether or not the
 *  fact still holds. */
export interface HelperConsentAnswer {
  method: IntegrationMethod
  note?: string
}

function helperConsentAskFromOpenError(err: unknown): HelperConsentAskEvidence | null {
  if (!(err instanceof RpcError)) return null
  return helperConsentAskFromData(err.data)
}

/**
 * The same evidence, read from the ask's own DATA — the shape both carriers
 * share: an `open` refusal and a pane's failed-reopen report (`shellFailure`)
 * carry `open.helperConsent.schema.json`'s object, so one reader serves both
 * and a second one cannot drift (nocx-oalo1.25).
 */
function helperConsentAskFromData(raw: unknown): HelperConsentAskEvidence | null {
  if (
    !raw ||
    typeof raw !== 'object' ||
    !('helperAsk' in raw) ||
    raw.helperAsk !== true ||
    !('host' in raw) ||
    typeof raw.host !== 'string' ||
    !('fingerprint' in raw) ||
    typeof raw.fingerprint !== 'string'
  ) {
    return null
  }
  let hostKey: HostKeyErrorEvidence | null = null
  if ('hostKey' in raw && raw.hostKey && typeof raw.hostKey === 'object') {
    const hk: unknown = raw.hostKey
    if (
      typeof hk === 'object' &&
      hk !== null &&
      'host' in hk &&
      typeof hk.host === 'string' &&
      'knownHostsHost' in hk &&
      typeof hk.knownHostsHost === 'string' &&
      'changed' in hk &&
      typeof hk.changed === 'boolean' &&
      'algorithm' in hk &&
      typeof hk.algorithm === 'string' &&
      'fingerprint' in hk &&
      typeof hk.fingerprint === 'string' &&
      'key' in hk &&
      typeof hk.key === 'string'
    ) {
      hostKey = {
        host: hk.host,
        knownHostsHost: hk.knownHostsHost,
        changed: hk.changed,
        algorithm: hk.algorithm,
        fingerprint: hk.fingerprint,
        storedFingerprint:
          'storedFingerprint' in hk && typeof hk.storedFingerprint === 'string'
            ? hk.storedFingerprint
            : undefined,
        key: hk.key,
      }
    }
  }
  return {
    host: raw.host,
    fingerprint: raw.fingerprint,
    profileId: 'profileId' in raw && typeof raw.profileId === 'string' ? raw.profileId : undefined,
    hostKey,
  }
}

/**
 * Whether `el` is somewhere the user types on purpose.
 *
 * Used to keep the terminal's document-level key rescue off other people's
 * fields. `isContentEditable` is checked too: a rich-text surface is a text
 * entry even though it is neither an input nor a textarea.
 *
 * When `terminalSurface` is supplied, controls inside that surface belong to
 * the terminal rather than to another text-owning surface. Paste deliberately
 * omits it: the dedicated terminal input still owns paste.
 */
function isTextEntry(el: Element | null, terminalSurface: Element | null = null): boolean {
  if (!(el instanceof HTMLElement)) return false
  if (terminalSurface?.contains(el)) return false
  if (el.isContentEditable) return true
  const tag = el.tagName
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT'
}

/**
 * A pane's one identity, and the moment its row exists.
 *
 * ONE SHAPE FOR BOTH ENDS: PaneManager.mintPane returns exactly this and
 * TerminalContent consumes exactly this, so "which pane is this" is not
 * answered twice in two vocabularies that agree until they do not.
 */
export interface PaneIdentity {
  /** The renderer-minted UUIDv7 (design §7). Durable, so it cannot come from
   *  a backend instance, and it is one identity for lifecycle history and
   *  secrets.paneClosed WHETHER OR NOT a row was ever written for it. */
  readonly paneId: string
  /**
   * True once the backend holds this pane's row; false when there is no
   * layout store to hold it, or the backend refused the create.
   *
   * NEVER REJECTS — a refusal is the `false` answer, not an error, because
   * every consumer has to handle "no row" anyway and a rejection would make
   * the ordinary case look exceptional.
   */
  readonly registered: Promise<boolean>
  /**
   * Where this pane's shell is asked to START, or undefined for the ordinary
   * "wherever an unconfigured local shell starts".
   *
   * A duplicate uses its source pane's directory; a restored local pane uses
   * its own saved directory. Neither injects a `cd` into the shell's history.
   */
  readonly startCwd?: string
  readonly restore?: boolean
}

/** A scrollback selection held across a transaction that would overwrite it. */
interface HeldRange {
  readonly range: Range
  readonly startNode: Node
  readonly startOffset: number
  readonly endNode: Node
  readonly endOffset: number
}

/** The window between a person's submit and the command's own bytes reaching
 *  the pty, as the pane's INPUT sees it: the intents produced in it, and
 *  whether a Ctrl-C cancelled the submission they were waiting for. INTENTS
 *  rather than bytes since nocx-zg3k3.3.1 — what the person did is what is
 *  held and what is delivered, and nothing here decides what a key is worth.
 *
 *  Two facts, one object, because they are one state: a cancelled window
 *  holds no keys — the interrupt discards the line it interrupted, and every
 *  key in here belongs to that line. Read as one take (takeHeldWindow) for
 *  the same reason. */
/**
 * The session a person's line was TYPED FOR (review round 6): the pane's bind
 * generation and the session id, taken at the moment of the Enter — before the
 * vault resolves a reference, before an attempt RPC, before anything can wait.
 *
 * Every async step between that Enter and the write carried the identity of
 * "the pane's session" instead, which is whatever is bound when the step
 * finishes: a reference line submitted in one session and resolved after a
 * reconnect was queued — and run — in its replacement. A command belongs to the
 * session it was typed for, and that is a fact only the Enter can answer.
 */
/** One command held for a session that is still proving itself: the resolved
 *  plan, the input target it was typed for, and the bind it was typed for. */
interface HeldSubmission {
  readonly plan: SubmitPlan
  readonly target: InputTarget
  readonly origin: BindIdentity
}

interface BindIdentity {
  /** The pane's monotonic bind token — the identity every check compares. */
  readonly generation: number
  /** The session it was bound to, for a log line that names which one; the
   *  rebind window makes it unusable as a key (see _bindIsCurrent). */
  readonly sessionId: string
}

/**
 * EVERYTHING THE COMPOSER'S SUBMIT PATH KEEPS FOR ONE BIND.
 *
 * Nine review rounds each found one more field that outlived the session that
 * owned it: a held queue, a held raw window, a startup flag, an integration
 * verdict, a pending attempt, a bind generation. Each was fixed where it
 * showed. This is the shape that stops the class (review round 9): all of it
 * lives HERE, one object per bind, created when a bind starts and REPLACED —
 * never mutated across — when the next one starts. Release, write and cancel
 * consult only the current object, so nothing a previous session held can be
 * read, released or delivered by the next.
 *
 * A new object starts with an UNKNOWN integration verdict (`integration` null,
 * `awaitsIntegration` false) in the phase `opening`: nothing is released on the
 * strength of the session that just went away, and nothing is written into a
 * handle that does not exist yet.
 */
class BindState {
  constructor(readonly generation: number) {}
  /** A one-shot panel bridge cannot follow a shell across a transport loss;
   *  each availability epoch of the bind owns its own AbortController so a
   *  recovery on the same bind mints a fresh signal without reviving retired
   *  frames. */
  panels = new AbortController()
  /** `opening` until _finishBind says the bind produced (or gave up on) its
   *  session; only `live` may release held submissions. */
  phase: 'opening' | 'live' = 'opening'
  /** The session id this bind produced, once it has one. */
  sessionId = ''
  /** A local input refusal waits for this handle's next attachment. */
  callHeld = false
  /** Fences an attachment arriving before the local refusal settles. */
  attachmentRevision = 0
  /** Human shell submits taken while the session is proving its shell's
   *  integration state, in the order the person made them (nocx-evj4b.1.6).
   *  Each entry carries the TARGET it was typed for and the BIND it was typed
   *  for, so a release cannot hand it to another target or another session. */
  readonly held: HeldSubmission[] = []
  /** True while the queue is being delivered: one chain, never two (round 1,
   *  sequence 2). */
  releasing = false
  /** Keys typed while a submit's bytes are on their way (the window
   *  holdRawUntilSubmitted arms), and whether a Ctrl-C cancelled it. */
  heldRaw: HeldWindow | null = null
  /** A submitted command is on the pty queue and its running fact has not been
   *  applied yet (nocx-atpw5.1.20). */
  submittedAwaitingStart = false
  /** The session's integration status as the backend revises it (nocx-dvql).
   *  null in a NEW bind means "unknown", which is not the same as the previous
   *  session's answer. */
  integration: SessionIntegrationChanged | null = null
  /** The ack's own field (nocx-ui8q6.6, nocx-ty0hc): whether THIS session
   *  entered the axis `starting`, read while `integration` is still null. */
  awaitsIntegration = false
  /** Whether THIS bind entered the axis at `starting` (the ack said so, or a
   *  `starting` fact arrived) — what lets a proved-but-not-yet-prompted
   *  session keep the composer (nocx-xn63t.6.27). */
  enteredIntegrationStartup = false
  /** Agent-run waits minted at submit, parked under the submit token until the
   *  authenticated start opens the block (nocx-2v80t.3.2). */
  readonly pendingAgentRuns = new Map<string, AgentRunWait>()
  /** An admitted attempt can be announced even when its RPC reply is lost. */
  readonly pendingAgentAdmissions = new Map<string, (attemptId: string) => void>()
  /** The store's entry id for an agent run's record, keyed by the renderer's
   *  own record id (nocx-9sqii). */
  readonly runEntryIds = new Map<
    number,
    { entryId: string | null; waiting: ((entryId: string) => void) | null }
  >()
  /** Intents already queued against this bind's handle. Signals are sent on
   *  their own path and never wait here (nocx-evj4b.1.12). */
  readonly callQueue: PendingSessionCall[] = []
}

interface HeldWindow {
  /** The intents, in the order they were produced. A cancelled window holds
   *  none. */
  keys: SessionIntent[]
  /** True once a Ctrl-C arrived in the window: the submission is not to be
   *  written, and nothing held for it is delivered. */
  cancelled: boolean
}

/** What an AGENT submission needs before any byte reaches the pty
 *  (ALX-2836): a ready prompt and an accepted lifecycle attempt, or an answer
 *  that says why not. A person's Enter keeps its fail-open contract, so this
 *  is passed only by submitAgentCommand — the one path whose caller can be
 *  told "no" in words. */
interface AgentSubmitAdmission {
  /** Called exactly once, when the submission is refused and nothing was
   *  written: neither the paste nor the Enter. */
  readonly refused: (reason: string, definitive?: boolean) => void
  /** Returns false when cancellation already owns the submission. */
  readonly accepted: (attemptId: string) => boolean
}

/** One agent submission, from the broker's request to the block's freeze
 *  (nocx-tjppv, ALX-2838).
 *
 *  `origin` is the Ask action the request said it belonged to, if any, and
 *  `bind` is the bind this pane held when the submit began: a block is only
 *  seated in that action's step when the same bind is still current and the
 *  authenticated start names this submission (see `_confirmAgentSeat`).
 *  `revoked` is the withdrawal that arrives before any proof: it removes the
 *  right to seat the block, and never the command's own execution — the
 *  bytes that are already out keep their one owner. */
interface AgentRunWait {
  ledgerId: number
  stopped: boolean
  resolve: (run: AgentRunCompletion) => void
  reject: (reason: unknown) => void
  /** Absent for a request bound to no Ask action: such a command is a
   *  standalone block and nothing may seat it. */
  origin?: RunRequestOrigin
  /** The bind the submit was typed for. */
  bind?: BindIdentity
  /** The correlation token the submit minted; the lifecycle echoes it. */
  submitId?: string
  /** The request was withdrawn before its start was proved (or its write
   *  never happened): no seat may be filled for it. */
  revoked?: boolean
}

/** Why an AGENT submission may not be typed into this lane, or null when it
 *  may (ALX-2836). A person's Enter has no such gate: its fail-open contract
 *  is stated at every early return in submitShellCommand.
 *
 *  `native` is NOT a refusal, and that distinction is load-bearing (review
 *  finding 5 of 66de4d10a). Without shell integration nothing here can say a
 *  command owns the terminal, and the backend deliberately permits a run there
 *  — "The command still runs" (ws_run.go) — so refusing would take the agent's
 *  only working lane away from every Plain SSH pane, and the reason would be a
 *  guess dressed as a fact. Every other state knows something: `running` is
 *  the reported incident, `lost` has no session to write to, and
 *  `desynchronized` is the kernel saying it cannot tell. */
function agentLaneRefusal(state: LifecycleState): string | null {
  switch (state.kind) {
    case 'prompt_ready':
    case 'native':
      return null
    case 'running':
      return 'run: the shell is not at a ready prompt, so the command was not sent — a previous command still owns this session'
    case 'lost':
      return 'run: the connection to this session was lost, so the command was not sent'
    case 'desynchronized':
      return 'run: nocx cannot tell whether this shell is at a prompt, so the command was not sent'
  }
}

/**
 * The backend could not say whether this pane's session is still running
 * (nocx-3an1s.1.5).
 *
 * NOT AN ABSENCE. A failed live inventory, a claim refused "Control plane
 * busy", a dropped socket and a refused replay are all the same fact here —
 * the question was not answered — and the helper's shell may be alive behind
 * every one of them. So this is the one error an adoption may throw that the
 * pane must NOT answer with a replacement shell. The pane keeps its surface,
 * says so with the inventory retry offer (mountSessionInventoryOffer), and
 * the card's retry asks again; only an ANSWERED absence opens a fresh shell.
 */
export class LiveSessionUncertainError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'LiveSessionUncertainError'
  }
}

/** The host callbacks a tab may hand a TerminalContent. Named rather than
 *  positional: they are all optional functions, so any misalignment between
 *  them type-checks cleanly and fails only in front of a user. */
export interface TerminalContentHooks {
  onInspectStep?: (step: StepInspection) => void
  onStepSourceRemoved?: (elements: readonly HTMLElement[]) => void
  /** Pushes the strip's optional second line — the tab's location, or ''
   *  when the title already says it. Only TerminalContent holds both halves
   *  of that question. */
  onSubtitleChange?: (subtitle: string) => void
  /** The program's own OSC 0/2 title, delivered separately from the
   *  composed display title. Agent-state classification keys on THIS,
   *  never on the composed title — which is usually a filesystem path or
   *  a command line (tabs.ts: the classifier must parse the program's
   *  title, not the tab label). Only TerminalContent knows the two
   *  apart, so it pushes the program title on its own hook. */
  onProgramTitleChange?: (programTitle: string) => void
  /** What an ENROLLED pane's driver says its screen is inviting
   *  (nocx-szb40.3), and the child agents its own chrome named (nocx-o1v0h).
   *  Pushed like the program title, and for the same reason: the content owns
   *  the session handle, the pane owns what the tab shows. Null when the pane
   *  stops being observed, and the children go with it — a pane nobody is
   *  observing has no rows to show, which is a different thing from a pane
   *  observed to have none. */
  onPaneObservationChange?: (state: DriverState | null, children: readonly PaneChild[]) => void
  /** The session is an alias (not a saved profile) and can be adopted as a
   *  nocx connection. True = adoptable, false = not. */
  onAdoptabilityChange?: (adoptable: boolean) => void
  /** The environment degraded or became uncertain — integration declined at
   *  open, or markers stopped on an integrated session (nested ssh, docker
   *  exec). Tab chrome renders at most this small warning mark
   *  (nocx-4t37.2); the capability statement itself lives in the rail. */
  onWarningChange?: (warning: boolean, label?: string) => void
  /** Whether this tab's session is on another machine (nocx-1el2h). True for
   *  a pane opened as an SSH connection and while a hand-typed `ssh` holds
   *  the pane; false again when that inline shell ends. The strip draws one
   *  server mark from it and derives nothing: the pane is the surface that
   *  knows where the Enter key goes. */
  onRemoteChange?: (remote: boolean) => void
  /** The pane's connection condition, whenever it changes (nocx: the
   *  reachability axis). The pane is the only place that holds every fact
   *  behind it — the liveness notifications and whether the session has ended
   *  — so it is the owner, and every surface reads the same answer. */
  onConnectionConditionChange?: (condition: ConnectionCondition) => void
  /** Where this pane reads "is what my session prints being written down"
   *  (nocx-22k1c.3). A plain tab records its output and produces no blocks,
   *  and the card has to be able to say both halves; the fact belongs to
   *  HistoryStatusStore and reaches the pane through here rather than being
   *  derived a second time. Absent in a pane assembled without it, which
   *  reads as "nothing known" and never as "nothing kept". */
  outputRecording?: OutputRecordingSource
  /** The pane entered or left an environment, so the ports panel's target
   *  changed without the active tab changing (nocx-695k.3). */
  onPortsTargetChange?: () => void
  /** The activeOrigin() answer changed without the active tab changing:
   *  a verified OSC 7 cwd arrived, the pane entered or left an
   *  environment, or the session died — each changes the machine the
   *  tab speaks for, and origin-following surfaces (the Files panel's
   *  reveal) must hear about it. Named onActiveOriginChange, not
   *  onCwdChange: OSC 7 is one cause, and a cwd-only hook would
   *  silently miss the other three. */
  onActiveOriginChange?: () => void
  /** Open the saved connection's editor on its host-integration field — the
   *  far helper axis's `host-settings` action. Only a pane opened from a saved
   *  profile answers it; an ad-hoc tab tells the person to save the
   *  connection instead (the axis fold carries that sentence). */
  onOpenHostSettings?: (profileId: string) => void
  /** The pane's own shell reported a VERIFIED directory it had not reported
   *  before (nocx-zkiv4). This is what a restore reopens the pane in, so it
   *  fires only for a cwd the shell itself sent (AD-5) and only while the
   *  pane is LOCAL: a path on a far host is not somewhere a local shell can
   *  be reopened, and storing one would send a restored pane to a directory
   *  that does not exist on this machine — or, worse, to a different one
   *  that does. Locality is read from the projection's own `isLocal`, which
   *  is inherited from the session and stays conservative, together with an
   *  empty host; the cwd event's host field is not that answer, because a
   *  host is written by an authenticated source and never by an OSC (AD-6).
   *  WHO records it is the caller's — the layout chain belongs to the pane
   *  manager, not to a pane. */
  onPaneCwdChange?: (cwd: string) => void
  /** An SSH connection failed because the vault is sealed. */
  onVaultSealed?: () => void
  /** An SSH connection failed because the host key is unknown or changed.
   *  The promise resolves true only after the user explicitly trusted the
   *  backend-issued known_hosts identity; mount then retries the same open.
   *  Abort closes a pending decision when the tab is closed. */
  onHostKeyError?: (evidence: HostKeyErrorEvidence, signal: AbortSignal) => Promise<boolean>
  /** An SSH connection needs a person's choice of integration method for
   *  this HOST before it may proceed (ADR-727g63tr decision 1 — the ask
   *  itself is ADR-0069) with the host-key evidence carried alongside when
   *  the same dial also needs a trust decision. The promise resolves with the
   *  chosen method, plus a sentence when the backend could not remember it;
   *  mount then retries, and the sentence goes to the pane's head. null means
   *  the person closed the dialog, or trusted only the host key, without
   *  choosing a method — the open fails. Abort closes a pending decision when
   *  the tab is closed. */
  onHelperConsentAsk?: (
    ask: HelperConsentAskEvidence,
    signal: AbortSignal,
  ) => Promise<HelperConsentAnswer | null>
  /** The reference picker's setup offer needs the setup dialog (no OS key):
   *  the vault layer owns it — wired by main.tsx to
   *  vaultController.openSetup. */
  onSetupVault?: () => void
  /** The reference picker's "Add a secret…" row: open the vault's own
   *  create dialog — wired by main.tsx to the Settings tab's Secrets page. */
  onCreateSecret?: (name: string) => void
  /** The snippet palette chord (⌥⌘P) was pressed in this pane — from the
   *  terminal-input path or from the editor's arbiter, both of which close this
   *  pane's own surfaces and then delegate here. The composition root
   *  opens the palette (design §10.1); one opener, two boundaries (AD-8). */
  onSnippetChord?: () => void
  /** The library the completion provider reads, and the acceptance the
   *  dropdown delegates (design §10.2). Both absent where no snippets
   *  service is wired: the provider is then not registered at all, and a
   *  snippet row cannot exist to be accepted. */
  snippets?: SnippetProviderDeps
  /** A snippet row was accepted in the dropdown — the composition root
   *  resolves the body NOW and fires it through the same path the palette
   *  and the toolbar menu use (AD-8: one owner for what a snippet becomes). */
  onSnippetAccepted?: (snippetId: string) => void

  /** What a session is called TO A PERSON — the pane's own display title,
   *  the words already on the tab (nocx-vnzek). A tool-call line in an
   *  answer names the session it touched with this instead of the session
   *  id, which is an internal handle. Only the pane manager can answer it:
   *  the session may be ANOTHER pane's, and a pane knows only its own.
   *  Absent in an embedding with no pane list, and then the line names the
   *  tool alone. */
  sessionName?: (sessionId: string) => string | null
  /** The model chip's other destination: the Roles page, where the model
   *  it is the same idea — a state names one page that repairs it — and
   *  wired by main.tsx to the Settings tab's Roles page. */
  onOpenAgentSettings?: () => void
  /** The approval receipt's second action: open Settings → Assistant
   *  permissions,
   *  where standing answers are managed (nocx-2019q). Beside onOpenAgentSettings for
   *  the one page that governs what it is about — and wired by main.tsx. */
  onManagePermissions?: () => void
  /** TAKE A LIVE SESSION BACK instead of opening a new one (design D5, §5).
   *
   *  The coordinator outlives this window, so a pane the layout chain brings
   *  back may still have its process running on the other side. When the
   *  backend named a live session for this pane, the pane manager supplies
   *  this; calling it claims that session and answers with a handle to it,
   *  and `openRequestedSession` never runs.
   *
   *  A THUNK, not a handle, because the claim must not happen before the pane
   *  mounts. One client owns a session at a time (D8), so claiming takes it
   *  from whoever holds it — a pane built during a restore and then disposed
   *  before it was ever shown must not have stolen anything on the way past.
   *  It is therefore called exactly where an open would have been called, and
   *  only then.
   *
   *  NULL IS A PROVEN ABSENCE, and only then does the pane open a fresh
   *  session: the backend listed a session for this pane and then said it
   *  holds no such session, or answered an inventory that names none. A
   *  REJECTION IS NOT A VERDICT (nocx-3an1s.1.5): a live list that could not
   *  be read, a claim that did not start, a dropped socket — none
   *  of those says the helper's shell ended, and falling back to `open` on
   *  one is what put a second shell over every live one. Such a thunk throws
   *  LiveSessionUncertainError instead; the pane keeps its surface, opens
   *  nothing, and offers the same retry a failed reattach already offers.
   *  Whoever supplies the thunk owns saying so to the person. */
  adoptSession?: () => Promise<SessionHandle | null>
  /** This session's home directory (nocx-9bpeq.13/.16, spec §3): ONE
   *  binding per session, shared with the terminal-link opener — the
   *  composition root builds it once (main.tsx) and hands the same
   *  instance to every pane that might open this session. Absent in an
   *  embedding with no source (a bare-bones host, most tests), and then
   *  no block or the composer ever learns a `~` path — cwdLabel's own
   *  rule for "home unknown" (the absolute path) still applies. */
  sessionHome?: SessionHomeSource
  /** Build THIS pane's own branch source (nocx-9bpeq.13 §3: "per pane,
   *  single-flight" — never shared, unlike sessionHome above). The
   *  composition root supplies a factory bound to the git client's
   *  open/close; TerminalContent calls it at most once, at construction,
   *  and disposes what it built on its own dispose. Absent in an
   *  embedding with no git client, and then no block or the composer
   *  ever shows a branch. */
  createBranchSource?: () => BranchSource
}

type SummonDecision =
  | {
      kind: 'ok'
      editor: CommandEditor
      targets: InputTargetRegistry
      agentId: string
    }
  | {
      kind: 'silent'
      reason: 'editor-visible' | 'no-running-command' | 'summon-pending' | 'summon-active'
    }
  | {
      kind: 'speak'
      reason: 'native-mode' | 'missing-assistant-target'
      message: string
    }
  | {
      kind: 'invariant'
      reason: 'editor-missing' | 'missing-live-container' | 'missing-marker-host'
    }

// No placeholder title — see the descriptor in tabs.ts for why. A tab with no
// name yet shows nothing rather than a word that is never the answer.
const FALLBACK_TITLE = ''

/**
 * Names a tab after its directory, the way every other terminal does.
 * Keeps the tail — the CSS ellipsis cuts from the right. The `~` spelling
 * itself has ONE owner (`homeRelation` in cwd-label.ts, the same decision
 * the prompt line renders from, nocx-1ebrs.45): at a known home the tab
 * reads `~`, under it the rooted `~/…` form, and with no known home the
 * raw tail stands — never a guessed `~`.
 */
function directoryLabel(cwd: string, home?: string): string {
  const path = cwd.trim().replace(/\/+$/, '')
  if (!path) return FALLBACK_TITLE
  if (path === '~') return path
  const rel = homeRelation(path, home)
  if (rel.kind === 'home') return '~'
  if (rel.kind === 'under') return `~/${rel.rest.slice(-2).join('/')}`
  return rel.segments.slice(-2).join('/')
}

/**
 * Tooltip for a cwd. When the value comes from session open (no OSC 7 yet)
 * the tooltip surfaces that fact (AD-5 fallback visibility).
 */
function cwdTooltip(cwd: string, fromOSC7: boolean): string {
  if (!cwd) return ''
  return fromOSC7 ? cwd : `${cwd} (initial cwd)`
}

/** The key as a person would write it (`ctrl+shift+P`), for the arbiter
 *  trace. Built only when decision tracing is on — see the arbiter. */
function keyLabel(e: KeyboardEvent): string {
  const mods = [e.ctrlKey && 'ctrl', e.metaKey && 'meta', e.altKey && 'alt', e.shiftKey && 'shift']
    .filter((m): m is string => Boolean(m))
    .concat(e.key)
    .join('+')
  return mods
}

/** The outcome of firing a snippet into the pane in front — and, when it
 *  was refused, why. A refusal is a refusal: the palette renders it in the
 *  panel and offers what the design names (§9.4, §11.1), rather than
 *  reporting a delivery that did not happen. */
export type SnippetFire =
  | { readonly ok: true; readonly where: 'editor' | 'pty' }
  | {
      readonly ok: false
      readonly reason:
        'no-owner' | 'multi-line-no-bracketed-paste' | 'unresolved-secret' | 'write-failed'
      readonly name?: string
    }

/** Who owns input in a pane right now — the ONE derivation behind every
 *  fire policy (design §9.2). Dependencies a policy needs beyond the owner
 *  (vault, renderer) are that policy's own check, not part of this
 *  question: 'pty' means a session exists, whether or not every policy has
 *  every tool it wants. */
type InputOwner = 'editor' | 'pty' | 'none'

/**
 * TerminalContent owns the painter, session, editor, scrollback, command
 * ledger, lifecycle kernel, and PTY resize policy. It receives geometry
 * through viewportChanged() — it NEVER interprets container geometry itself.
 */
/** A pane's last command block, as a surface quotes it (nocx-edhcu). */
export interface PaneBlock {
  readonly command: string
  readonly status: CommandStatus
  readonly exitCode: number | null
}

function isBlockScreenAnchor(value: unknown): value is BlockScreenAnchor {
  if (typeof value !== 'object' || value === null) return false
  const anchor = value as Record<string, unknown>
  return (
    typeof anchor.row === 'number' &&
    Number.isSafeInteger(anchor.row) &&
    anchor.row >= 0 &&
    typeof anchor.screenRevision === 'number' &&
    Number.isSafeInteger(anchor.screenRevision) &&
    anchor.screenRevision >= 0 &&
    (anchor.bufferKind === 'normal' || anchor.bufferKind === 'alternate') &&
    typeof anchor.bufferInstance === 'string' &&
    /^[1-9][0-9]*$/.test(anchor.bufferInstance) &&
    typeof anchor.cols === 'number' &&
    Number.isSafeInteger(anchor.cols) &&
    anchor.cols > 0 &&
    typeof anchor.rows === 'number' &&
    Number.isSafeInteger(anchor.rows) &&
    anchor.rows > 0
  )
}

/** One intent waiting for its turn at the pane's serial queue. Signals are not
 *  here: an interrupt goes on its own path, never behind anything
 *  (nocx-evj4b.1.12). */
type PendingSessionCall = { type: 'intent'; session: SessionHandle; intent: SessionIntent }

const oppositeWheelPress: Readonly<Record<string, string | undefined>> = {
  'wheel-up': 'wheel-down',
  'wheel-down': 'wheel-up',
  'wheel-left': 'wheel-right',
  'wheel-right': 'wheel-left',
}

function discardReversedWheelSteps(
  queue: PendingSessionCall[],
  session: SessionHandle,
  payload: string,
): void {
  if (!payload.startsWith('press wheel-')) return
  const [, button, x, y] = payload.split(' ')
  const opposite = oppositeWheelPress[button]
  if (!opposite) return
  const superseded = `press ${opposite} ${x} ${y}`
  // Only the contiguous unsent tail belongs to this reversal. A key, click,
  // change of target or other axis is an ordering boundary. The drain has
  // already removed the call whose reply it is waiting for.
  while (queue.length > 0) {
    const tail = queue[queue.length - 1]
    if (
      tail.session !== session ||
      tail.intent.kind !== 'mouse' ||
      tail.intent.orderedWheel ||
      tail.intent.payload !== superseded
    )
      break
    queue.pop()
  }
}

/** The live surfaces' palette: the current theme as a snapshot, one object
 *  per theme, so the painter can tell a theme change from a repeat read by
 *  identity (nocx-zg3k3.28). */
let livePaletteFor: {
  theme: ReturnType<typeof getCurrentTheme>
  snapshot: TerminalSnapshot
} | null = null
function livePalette(): TerminalSnapshot {
  const theme = getCurrentTheme()
  if (livePaletteFor?.theme !== theme) livePaletteFor = { theme, snapshot: fromITheme(theme) }
  return livePaletteFor.snapshot
}

export class TerminalContent extends BasePaneContent {
  // The live terminal is painted from accepted backend frames; no renderer
  // adapter is injected, and the backend remains authoritative for buffer kind.
  private session: SessionHandle | null = null
  private _metadataSessionId: string | null = null
  private _frameTitle: string | undefined
  private _frameCwdPath: string | undefined
  /** Session intents stay in user order. Adjacent committed-text intents
   *  coalesce while queued, so fast typing does not flood the bounded executor;
   *  keys and mouse events remain ordering fences. An interrupt is not here at
   *  all: it is sent immediately and cancels everything before it
   *  (nocx-evj4b.1.12). */
  private get _sessionCallQueue(): PendingSessionCall[] {
    return this._bind.callQueue
  }
  private _sessionCallSending = false
  private _sessionCallEpoch = 0
  private editor: CommandEditor | null = null
  private shellTarget: ShellInputTarget | null = null
  /** The input-target registry (ADR-0004 §3): a submitted document routes
   *  through active().submit — never a branch on "which mode am I in".
   *  Shell is the default; the person switches it explicitly through the
   *  caret indicator — click, or the ⌘/Ctrl+Enter chord, which flips the
   *  target and sends nothing (nocx-4wtlh). Registration and routing ARE
   *  this slice. */
  private inputTargets: InputTargetRegistry | null = null
  /** The editor-side per-target store (ADR-0004 §3, nocx-4ff.7): drafts
   *  and session history keyed by the REGISTRY's target id. The draft
   *  swap below reads and writes it on every switch; the per-target
   *  recall corpus serves from it. A third target gets both by
   *  registering — nothing here names a target. */
  private targetState = new TargetState()
  /** Per-target recall queries, keyed by target id — the same keyed-lookup
   *  seam as the registry, never a branch on the id. The SHELL's corpus is
   *  the persistent store (with the ledger fallback); a question is not a
   *  command and never enters the store, so the agent — and any target
   *  without a registration — recalls its own recorded corpus. */
  private targetRecall = new Map<string, RecallQuery>()
  /** The id of the target the editor currently wears — the OUTGOING side
   *  of a switch, tracked here because the registry's change notification
   *  names only the incoming target. */
  private activeTargetId: string | null = null
  /** THE DRAFTS THIS PANE HANDED BACK TO THE PERSON, by target id
   *  (nocx-evj4b.1.8, P2). One rule for every path that restores a line — a
   *  settle returning the held ones, a verdict vetoed after its startup
   *  settled, a shell draft written while Ask was active — set at the one
   *  place they all pass through (`_keepRestoredShellDraft`). The ownership
   *  projection hides the composer at a non-ready fact unless the line is
   *  typed AND focused, so a restored draft shown without focus was hidden in
   *  the same update and the person's text vanished into an invisible box. A
   *  restored draft keeps the composer of ITS OWN target visible whenever that
   *  target is the one shown, until the person submits or clears it. */
  private readonly _restoredDrafts = new Set<string>()
  private agentTarget: AgentInputTarget | null = null
  /** The editor is SUMMONED: the person asked for it over a command that is
   *  still running (nocx-92gfl).
   *
   *  The hidden editor is deliberate and stays. An inline TUI on the normal
   *  buffer needs both its ROWS and its KEYS, and nocx cannot tell `top`
   *  from `du -Hs` without sniffing the stream, which AD-6 forbids — so any
   *  design has to work identically for both, and hiding by default does.
   *  What was missing was a way back IN, because asking about the command
   *  is not running a second one: `agent.ask` travels the control plane and
   *  never touches the pty, so a busy shell is no obstacle to it.
   *
   *  It is an axis of the SHOW question only, never a second authority. The
   *  current answer temporarily occupies the frozen stack alone; its terminal
   *  close returns the same editor and read-only grid beneath every answer.
   *  `inputOwner()` still derives from `editor.isVisible`, and the summon ends
   *  only after both the command has stopped and every summoned answer is
   *  terminal. */
  /** The one live frame displayed while the summoned editor is open. The
   *  backend keeps producing frames underneath it; this is presentation state only. */
  private _pinnedFrame: CapturedFrame | null = null
  /** A captured frame waiting for the ask submit seam to mint its askId.
   *  This is distinct from the display pin: Escape ends the display
   *  immediately, while the read pin ends at the stopped turn's existing
   *  terminal seam. */
  private _freezeFrameView: HTMLElement | null = null
  /** Inline position is temporarily set because alternate/fullscreen live
   *  containers do not otherwise establish the frame view's containing block. */
  private _freezeFrameParentPosition: string | null = null
  /** Disposes the drawer header's Solid fragment (the kit's StatusDot) with
   *  the stack it belongs to (ALX-3374 / nocx-ti30g). The header is part of
   *  the drawer surface, not of the editor, so it lives and dies with the
   *  stack — that is what lets the frozen screen's status stay on screen for
   *  the whole dialogue instead of being mounted per summon. */
  private _summonHeaderDispose: (() => void) | null = null
  /** Prevent two concurrent capture transactions from both summoning. */
  private _summonPending = false
  /** Prevent concurrent visible-editor frame captures from replacing one
   *  another while the target chord is being pressed repeatedly. */
  private _automaticCapturePending = false
  private _summoned = false
  /** The target the summon displaced, restored when the summon ends and the
   *  draft is empty.
   *
   *  Restoring what was there rather than assuming "shell" is one line more
   *  and one defect fewer: the ordinary case IS shell (the person submitted
   *  a command, so the shell was active), and the case that is not is real —
   *  the assistant's own `run` puts a pane in `running` while the person is
   *  in Ask. Forcing shell there would undo a choice the person made and
   *  the summon never touched. */
  private _summonRestoreTargetId: string | null = null
  /** Every answer opened by this command's summon, in ask order. A terminal
   *  answer stays in the absolute stack so the same composer can return below
   *  it; command completion reparents these exact nodes into scrollback. */
  private _summonedAnswers: {
    el: HTMLElement
    terminal: boolean
    running: RunningBlockActions | undefined
  }[] = []
  private _summonedCommand: BlockRecord | null = null
  /** The owner whose frame was captured for the automatic attachment. It is
   * separate from the summon parent because a running block may own a summon
   * without being a frozen screen attachment. */
  private _automaticFrameOwner: BlockRecord | null = null
  /** The most recent visual freeze that can own a later screen read. It is
   *  valid only while a newer accepted backend frame has arrived after it. */
  private _lastFrozenBlock: BlockRecord | null = null
  /** The frozen block whose automatic attachment was requested before the
   *  accepted screen made it eligible. notify.raise is delivered when the
   *  marker is INGESTED, not when its frame is ACCEPTED here, so the chord
   *  can land one frame early; the gesture must not be refused once and
   *  forgotten (nocx-1ebrs.66.1.13). */
  private _pendingAutomaticAttachment: BlockRecord | null = null
  /** The accepted screen revision at the prompt boundary. Only a later
   *  backend frame may attach this screen to the frozen block. */
  private _screenHandbackRevision = -1
  /** The screen as it stood at that revision, or null when a later frame had
   *  already been accepted by the time the boundary arrived. A newer revision
   *  alone is not a write: a resize answers with a new revision of the same
   *  screen. So the baseline is retaken whenever the geometry moves, and only
   *  a screen whose text differs from it is one something is still writing. */
  private _screenHandbackSnapshot: ScreenSnapshot | null = null
  /** A finished block is not a live screen until the following promptBoundary
   *  has been observed. This closes the gap where the shell prompt bytes parse
   *  before their control-plane boundary arrives. */
  private _screenHandbackAwaitingBoundary = false
  /** A prompt boundary whose screen has not been accepted yet. It stays the
   *  one fact that ends the frozen screen's hold, so it is applied by the
   *  accepted-frame handler rather than discarded (nocx-atpw5.1.28). */
  private _deferredPromptBoundary: number | null = null
  /** The newest frame a hidden pane was sent and has not applied yet, and the
   *  animation frame that will apply it (nocx-07ymy). One slot, because a
   *  frame is a whole snapshot: a later one supersedes the one it replaces. */
  private _heldHiddenFrame: SessionFrame | null = null
  private _heldHiddenHandle = 0
  /** Whether the next frame a hidden pane is sent applies at once. Open at
   *  rest — a lone frame, which is what most output produces, is applied
   *  synchronously exactly as before — and closed by every apply until the
   *  animation frame after it, so a burst spends one apply per display frame. */
  private _hiddenGateOpen = true
  /** Applies one frame through the mount's own handler. Set by mount, so the
   *  coalescing above and the flush below reach the same code a visible pane
   *  runs. */
  private _acceptFrame: ((frame: SessionFrame) => void) | null = null
  /** The one presentation-owned stack. Answers scroll in its first child and
   *  the existing editor occupies its final flex seat while the summon is
   *  active; neither surface is rebuilt. */
  private _summonStack: HTMLElement | null = null
  private _summonAnswerList: HTMLElement | null = null
  /** Whether the answer list is following its tail — the same owner the outer
   *  scrollback uses (`scrollback/tail-follow.ts`). The memory is the point:
   *  this list is a nested absolute surface and can be measured mid-layout,
   *  and a derivation taken fresh on every mutation loses the person's intent
   *  permanently on one zero reading (nocx-yfpxl). */
  private _summonTail = new TailFollow()
  /** The seam's solid root, disposed with the stack that carries it. */
  private _summonSeamDispose: (() => void) | null = null
  /** Keeps the frozen screen's box off the assistant's rows: the stack is an
   *  overlay, so without this the screen is not shortened but COVERED. */
  private _summonStackObserver: ResizeObserver | null = null
  /** Watches the scroller's own content width (nocx-zg3k3.30). */
  private _scrollerWidthObserver: ResizeObserver | null = null
  private _fontMetricObserver: ResizeObserver | null = null
  private _fontUnsub: (() => void) | null = null
  private _fontRefreshFrame = 0
  private _fontRefreshPending = false
  /** The scroller's width moved while a program held the pane; the refit
   *  waits for the next prompt (nocx-zg3k3.30). */
  private _scrollerRefitOwed = false
  /** The height the person last dragged the assistant to, in px. Null until
   *  they touch the seam: until then the stylesheet owns the default, so
   *  there is one owner of that number rather than two that drift. */
  private _summonAnswersHeight: number | null = null
  private _setSummonAnswersHeight: Setter<number> | null = null
  private _summonEditorHome: { parent: Node; nextSibling: ChildNode | null } | null = null
  /** The chat outlives its overlay while the command it describes still runs
   *  (ALX-3364). Closing the drawer over a running command must HIDE the
   *  conversation — not pour it under the command in the shared feed, where a
   *  long chat drags the live output off screen and the next one seats above
   *  it. The answers stay in `_summonedAnswers`, in ask order, in a stack that
   *  is out of the layout; the chip below is the way back. */
  private _summonHidden = false
  /** The compact marker that says a chat exists for the running command and
   *  opens it again (ALX-3364). A placement wrapper around the kit's own
   *  Button — the surface places a kit control and never repaints it. It sits
   *  first in the running command header's right group, where the person is
   *  already looking at the command it belongs to (ALX-3374 / nocx-ti30g). */
  private _summonChip: HTMLElement | null = null
  /** The chip's one Button, created once and REPAINTED in place. Replacing
   *  the node on every state change is what threw away its keyboard focus:
   *  a person who had tabbed onto `Chat · thinking` lost their place the
   *  moment the background answer finished, and the next Enter went nowhere
   *  (review of PR #1056). */
  private _summonChipButton: HTMLButtonElement | null = null
  /** The chip's last painted state, so a repeat of the same fact does not
   *  repaint the control under a pointer resting on it. A change of state does
   *  repaint it: the icon, the tone and the label are part of what changed. */
  private _summonChipState: string | null = null
  private scrollback: ScrollbackController | null = null
  /** The pane context strip, above `.scrollback-layout` (decision §1 item
   *  3). Facts pushed from the same seam that already feeds the composer's
   *  PromptContext (`_applyEnvironmentView`, `_onHomeKnown`,
   *  `_onBranchChanged`) — see `_syncPaneContext`. */
  private paneContext: HTMLElement | null = null
  /** The running-state footer (decision §1, "Running-state gap"), mounted
   *  once beside the composer and shown/hidden by `_syncLifecycleOwnership`
   *  — never both surfaces visible at once. */
  private ledger: CommandLedger | null = null
  /** The vault RPC client, built over this tab's WS client (the shared
   *  dispatcher — the sealed-access seam it carries is already installed at
   *  the app root). */
  private vault: VaultClient | null = null
  /** The after-submit capture receipts, keyed by the frozen block each one
   *  is mounted in. Several can be open at once: an offer lives until it is
   *  answered, and deciding about a key is rarely the next thing anyone
   *  does — you run one more command first, and under the old
   *  one-at-a-time rule that lost the offer for good.
   *
   *  `receipt` is the newest of them: the one ⌘S acts on and the one the
   *  focus-bounce yields to. */
  private readonly receipts = new Map<HTMLElement, BlockReceipt>()
  private receipt: BlockReceipt | null = null
  private receiptBlockEl: HTMLElement | null = null
  /** Capture id → the block its receipt is mounted in, so a hover
   *  emphasises the chip in the RIGHT block when several are open. */
  private readonly receiptChipBlocks = new Map<string, HTMLElement>()
  /** Ledger record id → the block record captured at onComplete time (the
   *  same object freezeBlock mutates in place). The ack is an async round
   *  trip, so by the time it resolves the block is frozen — but the user
   *  may have submitted again or cleared the scrollback; the identity is
   *  checked against the live DOM, never looked up as "the most recent
   *  block". */
  private readonly pendingReceiptBlocks = new Map<number, BlockRecord>()
  /** Capture id → the redaction span of the chip in the block's command
   *  line, for the receipt's hover emphasis (chips carry the span; rows
   *  carry the capture id). */
  private readonly receiptChipSpans = new Map<string, { start: number; end: number }>()
  /** The run tool's pending completions (nocx-tjppv), keyed by the block
   *  each agent submission opened — the SAME object the freeze mutates in
   *  place, so a freeze resolves exactly the waiter whose command finished.
   *  The ledger id is minted at submit by the ordinary path; the waiter
   *  resolves when the block's VISUAL freeze lands (onBlockFrozen) with
   *  the completed run body. */
  private readonly agentRuns = new Map<BlockRecord, AgentRunWait>()
  /** The same waits, keyed by the attempt the authenticated start named — how
   *  the bind's proof finds the submission it proves (ALX-2838). One entry
   *  per attempt, removed the moment the seat is confirmed or refused. */
  private readonly agentRunWaits = new Map<string, AgentRunWait>()
  /** Agent run waits minted at submit, before the runtime has named the
   *  attempt (nocx-2v80t.3.2): the submit opens no card, so the waiter is
   *  parked under the submit token and transfers to the block when the
   *  authenticated start opens it (_openAuthenticatedBlock). */
  private get pendingAgentRuns() {
    return this._bind.pendingAgentRuns
  }
  /** The store's entry id for an agent run's record, keyed by the renderer's
   *  own record id: opened at submit (only a run needs one), filled by the
   *  history.recorded receipt, and removed when the run resolves. `entryId`
   *  is null until the store has answered; '' is the store's answer that it
   *  wrote no row (nocx-9sqii). */
  private get runEntryIds() {
    return this._bind.runEntryIds
  }
  /** Renderer record ids awaiting the backend-owned history.recorded receipt. */
  private readonly attemptEntryIds = new Map<string, number>()
  /** Receipts can precede the lifecycle.submitAttempt response. */
  private readonly earlyHistoryReceipts = new Map<string, HistoryRecorded>()
  /** The prompt's vault surfaces: the '@' picker, the composition-time
   *  candidate, and the resolve-at-submit wiring. */
  private promptVault: PromptVaultController | null = null
  private completion: CompletionController | null = null
  private recall: RecallOverlay | null = null
  /** Marks are either whole-block grants or row windows selected by gesture.
   *  The absent window is the explicit whole-block form. */
  /** The answer being written right now outside a summon, and the Stop its
   *  own menu carries. Null between turns. */
  private assistantChatActive = false
  private assistantChatChange: ReturnType<AgentClient['newChat']> | null = null
  private _liveAnswer: { el: HTMLElement; running: RunningBlockActions } | null = null
  private grantedBlocks: GrantBlock[] = []
  private grantController: GrantController | null = null
  /** A selection offers a grant; only the body-level control confirms it. */
  private markAffordance: MarkAffordance | null = null
  private readonly runningActions: RunningBlockActions = {
    // ONE OWNER, and it is the block manager: it is what draws the running
    // chrome this control lives in — the `cmd-block-running` class, the Stop
    // button itself, `runningBlock` — so it is also what answers "does this
    // control still belong to this block". The lifecycle kernel answers a
    // DIFFERENT question (is the pane's execution open) and it learns the
    // answer LATER than the manager does: the submit is answered before the
    // running fact lands, so ANDing it in here dropped the click in that
    // window, silently. Measured on webkit 2026-09-16, running
    // e2e/terminal-screen-register-mockup-pass.spec.ts's Stop test repeatedly
    // in the container: 4 failures in 30 and 1 in 30, each with the keydown,
    // keypress and click all reaching the button (defaultPrevented false on
    // every one) and the block still `cmd-block-running` with no toast
    // anywhere — and in the run probed for it, a second press 1.5s later
    // cancelled the command, which is what a dropped gesture looks like and
    // what a broken button does not. The same gate guards the ⋮ menu's Stop
    // item below, which is the other door to this handler.
    isActive: (blockEl) => this.scrollback?.blockManager.runningBlock?.el === blockEl,
    isGranted: (blockEl) => this.grantedBlocks.some((grant) => grant.blockEl === blockEl),
    grantsAvailable: () => this.grantsAvailable(),
    toggleGrant: (blockEl) => this.toggleGrant(blockEl),
    stop: () => this.signalActiveCommand('stop'),
    interrupt: () => this.signalActiveCommand('interrupt'),
    returnToGrid: () => this.takeKeyboardToGrid(),
  }
  /** True from pointerdown until pointerup: the person is still choosing
   *  what to select. */
  private _selectionGestureLive = false
  /** True when the live gesture began inside this pane's scrollback: the
   *  gesture, not the element under the pointer when it ends, is what
   *  copy-on-select answers to. A command that finishes mid-selection freezes
   *  its block and moves the layout, and the release then lands outside the
   *  scrollback with the selection intact. */
  private _selectionGestureInScrollback = false
  /** Set while the live-grid press is focusing its intent element, so the
   *  focus report is held until the release tells a click from a drag
   *  (nocx-wia4w). */
  private _gridPressFocusing = false
  /** A live-grid press took keyboard focus and owes the session the focus
   *  report only if the gesture ends as a click rather than a selection. */
  private _gridPressFocusPending = false
  private readonly onSelectionPointerDown = (event: Event): void => {
    this._selectionGestureLive = true
    this._gridPressFocusPending = false
    const target = event.target
    this._selectionGestureInScrollback =
      target instanceof Node && this.scrollback?.scrollbackArea.contains(target) === true
  }
  private readonly onSelectionPointerUp = (event: Event): void => {
    const cancelled = event.type === 'pointercancel'
    if (!this._selectionGestureLive) return
    this._selectionGestureLive = false
    // The gesture is over and the range is final: ask the same handler the
    // selection events go through, so there is one place that decides.
    this.onSelectionChange()
    this.settleDeferredBounce()
    if (!this._gridPressFocusPending) return
    // Wait for the painter's own pointerup listener to settle the gesture:
    // a press whose pointer left the drag slop was a selection, even when it
    // was released back on the pressed cell. Only a click reports the focus
    // change it made to the program.
    queueMicrotask(() => {
      if (!this._gridPressFocusPending) return
      this._gridPressFocusPending = false
      if (cancelled || this._selectionGesture?.draggedSincePress() === true) return
      this.onSessionIntent({ kind: 'focus', payload: 'in' })
    })
  }
  /** The copy waits for mouseup rather than pointerup, on the document
   *  rather than the scrollback: the painter's live-grid gesture
   *  (painter/selection-gesture.ts) settles a card-to-live drag on pointerup
   *  and clears the native range before mouseup, so a copy here never
   *  writes a second value over its own. */
  private readonly onSelectionMouseUp = (): void => {
    if (this._selectionGestureInScrollback) {
      this._selectionGestureInScrollback = false
      this.copyScrollbackSelection()
    }
    this.settleDeferredBounce()
  }
  /** Set while a focus bounce waits for the pointer gesture that caused it. */
  private _bounceAfterGesture = false
  /** Set while a finished selection over frozen output is on screen: the
   *  focus goes back to the editor on the next key, not before, so the
   *  selection a person just made stays visible. */
  private _bounceOnKey = false
  /** The end of a pointer gesture that moved focus out of the editor. A click
   *  (nothing selected) bounces at once, as it always did; a selection over
   *  the scrollback keeps it and bounces on the next key instead. */
  private settleDeferredBounce(): void {
    if (!this._bounceAfterGesture) return
    this._bounceAfterGesture = false
    const sel = window.getSelection()
    if (
      sel &&
      !sel.isCollapsed &&
      sel.anchorNode !== null &&
      this.scrollback?.scrollbackArea.contains(sel.anchorNode) === true
    ) {
      this._bounceOnKey = true
      return
    }
    this.bounceFocusToEditor()
  }
  /** Focus bounce (P0-4): focus that lands in the pane outside the editor goes
   *  back to the editor, except where it was sent on purpose. */
  private bounceFocusToEditor(): void {
    if (!this.editor?.isVisible) return
    const active = document.activeElement
    // The receipt's review mode is the ONE place in this design where
    // focus leaves the editor: ⇧⌘S parks it in the name fields. The
    // bounce must yield to it, or the caret snaps straight back and the
    // receipt cannot be edited at all.
    //
    // A block's own ⋮ is the other, and so — since nocx-9bpeq.12 round
    // 4 — is a running block's Stop button: both live inside the pane
    // like any other scrollback content, so an unconditional bounce
    // took the caret back the instant either took focus and the
    // keyboard path to them (ADR-0008) could never land.
    // `[data-block-control]` is the identity blocks.ts stamps on BOTH
    // (round 6 — `data-block-actions` names the ⋮ alone, uniquely,
    // and is not this guard's business; keying this check on it too
    // is what let Stop and the ⋮ collide under a single-match query
    // in a dozen other consumers). The ⋮'s menu needs no exception of
    // its own — ContextMenu renders into document.body through a
    // Portal, outside this listener's `target`, so a menu item taking
    // focus never fires this handler at all; when the menu closes it
    // returns focus to the ⋮ (ContextMenu's own releaseFocus), which
    // lands here and is covered by the same guard.
    if (
      active &&
      (this.editor.rootContains(active) ||
        isTextEntry(active, this.scrollback?.terminalLiveContainer) ||
        (this.scrollback?.terminalLiveContainer.contains(active) && !this._restoredShellDraft()) ||
        this.receipt?.root.contains(active) ||
        active.closest('[data-block-control]') ||
        // …AND THE MENU A RIGHT-CLICK OPENS, which is the one overlay created
        // DURING the gesture rather than after it (nocx-a9x6u). A press on a
        // block arms this bounce; the contextmenu that arrives between that
        // press and its release opens the block's menu and focuses its first
        // row; the release then took the keyboard straight back out of it, so
        // the menu was visible and dead — Escape and the arrows reached the
        // composer. The ⋮'s menu never met this because it opens on click,
        // after the release. A row of the kit's menu is an owner the gesture
        // chose, exactly as the ⋮ and Stop are.
        active.closest('.ui-context-menu'))
    )
      return
    this.editor.focus()
  }
  /** DOM block copy-on-select (P0-5). Frozen output only. Copy-on-select is
   *  the terminal's convention and it belongs to text you can only read:
   *  selecting output is how you take it. In the EDITOR the same gesture
   *  means the opposite — you select in order to replace — so copying there
   *  overwrites the clipboard with the very text about to be deleted. The
   *  owner selected part of a header to paste a key over it and the key was
   *  gone. Explicit Ctrl/Cmd+C still copies from the editor; nothing takes
   *  the clipboard unasked. */
  private copyScrollbackSelection(): void {
    const sel = window.getSelection()
    if (!sel || sel.isCollapsed) return
    const text = sel.toString()
    if (!text) return
    if (!this.scrollback?.scrollbackArea.contains(sel.anchorNode)) return
    if (shouldCopy(text)) {
      this.clipboard.writeText(text).catch((e) => {
        console.warn('nocx: clipboard write failed (block selection)', e)
      })
    }
  }
  private readonly onSelectionChange = (): void => {
    const selection = window.getSelection()
    if (!selection || selection.isCollapsed || selection.rangeCount === 0) {
      this.markAffordance?.hide()
      return
    }
    // AN OFFER IS MADE ABOUT A FINISHED SELECTION (nocx-hp8p2.16).
    // selectionchange fires on every pixel of a drag, so the button appeared
    // under the pointer while the person was still choosing what to select —
    // it named a range they had not finished making, and it moved as they
    // moved. The pointerup above brings the handler back with the range they
    // actually meant. A keyboard selection has no gesture and is unaffected.
    if (this._selectionGestureLive) {
      this.markAffordance?.hide()
      return
    }
    const range = selection.getRangeAt(0)
    // The frozen screen is markable too, and only this surface knows which
    // attachment its rows belong to (nocx-hp8p2.7).
    const grant = grantBlockFromSelection(selection, this.automaticFrozenGrant())
    if (!grant || !this.scrollback?.scrollbackInner.contains(grant.blockEl)) {
      this.markAffordance?.hide()
      return
    }
    const rects = Array.from(range.getClientRects())
    const rect = rects[rects.length - 1]
    if (!rect) {
      this.markAffordance?.hide()
      return
    }
    // AND IT IS ONLY THIS SURFACE'S SELECTION WHEN THERE IS AN OFFER TO MAKE
    // (nocx-a7mw7.7). Everything below claims the selection in order to keep
    // an offer alive under it. A target that routes to the shell makes no
    // offer, so the claim buys nothing and costs the caret: a person reading
    // output mid-command lost the composer's focus to protect a button that
    // was never going to appear. In Run the selection stays what it looks
    // like — ordinary, selectable, copyable text — and the composer keeps
    // the keyboard.
    if (!this.grantsAvailable()) {
      this.markAffordance?.hide()
      return
    }
    // ── THE SELECTION HAS ONE OWNER, AND IT IS THIS SURFACE (nocx-45vkz) ─
    //
    // The scrollback is about to offer a grant over this selection, so it
    // must also hold the focus that decides who may move it. CodeMirror
    // restores the DOM selection into its own document whenever it holds
    // focus and the selection is anchored outside it — correct behaviour for
    // a focused editor, whose caret IS the DOM selection — and it did so
    // about 50ms after a selection made in the scrollback WITHOUT the mouse
    // drag that would have moved focus first. The guard at the top of this
    // handler then saw a collapsed selection and hid an offer nobody had had
    // time to press. Both surfaces owned one input and the composer won by
    // evaluation order; the loser went on advertising a grant it could no
    // longer deliver (AGENTS.md).
    //
    // Released here rather than taught to the editor, because "do not
    // restore a selection anchored outside my root" leaves the composer
    // focused with a caret the document selection no longer shows — two live
    // claims still, just neither of them visible. A real mouse drag already
    // ends with the focus off the composer; this makes every other way of
    // selecting agree with it. Nothing is lost by it: the first character
    // typed goes back into the prompt through the global keydown rescue,
    // exactly as it does after a click on a block.
    //
    // AND THE RELEASE MUST NOT TAKE THE SELECTION WITH IT. Blurring an
    // editing host is itself a selection change on some engines: WebKit
    // empties the document selection along with the host that held it —
    // measured, rangeCount goes 1 to 0 synchronously inside blur(), and the
    // selectionchange announcing it arrives a frame later — while Chromium
    // leaves the selection where it was. Left alone, this handler's own blur
    // came back to it as a collapsed selection and it hid the offer it had
    // just shown. So the claim is RE-ASSERTED here rather than assumed to
    // have survived, and the event the blur provokes then finds the range
    // already back in place and re-shows this same offer instead of hiding
    // it. The condition is on what the selection actually holds afterwards,
    // never on which engine is running, so neither is the special case; and
    // re-asserting is what a claim of ownership means — the surface that
    // takes the focus keeps the selection it took it for, so the highlight a
    // person made stays under the offer they are being made.
    const active = document.activeElement
    if (active instanceof HTMLElement && this.editor?.rootContains(active) === true) {
      const startNode = range.startContainer
      const startOffset = range.startOffset
      const endNode = range.endContainer
      const endOffset = range.endOffset
      active.blur()
      const held = window.getSelection()
      const heldRange = held !== null && held.rangeCount > 0 ? held.getRangeAt(0) : null
      const survived =
        heldRange !== null &&
        heldRange.startContainer === startNode &&
        heldRange.startOffset === startOffset &&
        heldRange.endContainer === endNode &&
        heldRange.endOffset === endOffset
      if (!survived && held !== null) {
        range.setStart(startNode, startOffset)
        range.setEnd(endNode, endOffset)
        held.removeAllRanges()
        held.addRange(range)
      }
    }
    this.markAffordance?.show(
      {
        left: rect.left,
        top: rect.top,
        right: rect.right,
        bottom: rect.bottom,
      },
      grant,
    )
  }
  private lifecycle = new LifecycleKernel()
  private _historyRecordedUnsub: (() => void) | null = null
  private _lifecycleUnsub: (() => void) | null = null
  private _lifecycleChangeUnsub: (() => void) | null = null
  private indicator: TargetIndicator | null = null
  /** Re-pushes the composed title after the projections have reconciled
   *  the ledger from a kernel change (a completion ends the running
   *  command; the ledger must already reflect it). Registered AFTER the
   *  projections' own subscriber so it always sees the reconciled state. */
  private _titleReconcileUnsub: (() => void) | null = null
  /** Unsubscribe from the reconnect report, which is what gives a restore
   *  that raced a dropped socket its second chance (nocx-m3fqk). */
  private _ledgerReconciledUnsub: (() => void) | null = null
  /** Invalidates reads that started before a replay completed. */
  private _noticeRevision = 0
  private _restoreRetryUnsub: (() => void) | null = null
  /** The pane's readiness store (nocx-rikz5): the ONE holder of
   *  agent.status in this renderer (AD-8). The ask target's refusal path
   *  and the composer's model chip both read it; neither calls the method
   *  itself. */
  private readiness: AgentReadiness | null = null
  private _readinessUnsub: (() => void) | null = null
  /** Unsubscribe from the renderer's own configuration writes
   *  (nocx-1ebrs.66.1.28): a default model set on the Settings pane while
   *  this pane is already in front has no show to catch up on, and the chip
   *  would go on naming the model from before it. */
  private _aiConfigUnsub: (() => void) | null = null
  /** Unsubscribe from the reconnect report for the readiness refresh — its
   *  own registration rather than a second statement inside the restore's,
   *  so removing either leaves the other alone. */
  private _readinessRetryUnsub: (() => void) | null = null
  /** The pending restoration episode (ADR-0024 decision 8): the fence the
   *  shell must write to the pty and the generation to acknowledge, captured
   *  from the lost fact. Non-null from the moment the channel is declared
   *  dead until the acknowledgement lands — the span in which this tab is
   *  neither an authenticated terminal nor advertised as a usable
   *  conventional one. */
  private _recovery: { episodeId: string; sighted: boolean } | null = null
  /** True while the acknowledgement is in flight: the one-shot fence can
   *  be sighted more than once before the await resolves, and only the
   *  first sighting may claim the episode. */
  private _recoveryAcking = false
  private _recoveryAckClaim: {
    bindGeneration: number
    sessionId: string
    episodeId: string
  } | null = null
  /** THE ONE PER-BIND OBJECT (review round 9): everything the composer's
   *  submit path keeps for one session. A new bind REPLACES it — never mutates
   *  it across — so release, write and cancel can only ever consult the
   *  session that is current. See BindState for the fields and why they are
   *  one object. */
  private _bind: BindState = new BindState(0)
  private sudoCard?: {
    attemptId: string
    mount: (host: HTMLElement) => void
    cancel: () => void
  }

  /** Monotonic identity for the pane's current session bind. Async
   *  acknowledgements from an old shell may settle after reconnect, but they
   *  must never mutate the new shell's episode. */
  private get _bindGeneration(): number {
    return this._bind.generation
  }
  /** The disposable projections (ADR-0024 §5–§7, bead nocx-u7uh.7): the
   *  ledger, history and the block model, driven by this kernel. */
  private _projections: LifecycleProjections | null = null
  private _globalKeydown: ((e: KeyboardEvent) => void) | null = null
  /** The ONE recogniser of the target chord (nocx-a7mw7.6), in capture. */
  private _targetChordKeydown: ((e: KeyboardEvent) => void) | null = null
  /** The ONE recogniser of the copy chord over a live-grid selection
   *  (nocx-1ebrs.19.1), in capture, beside the target chord's. */
  private _copyChordKeydown: ((e: KeyboardEvent) => void) | null = null
  private _cwd = '~'
  /** True only when _cwd came from a verified OSC 7 report (AD-5): the one
   *  cwd a composition layer may hand to files.open as rootPath (D2). A
   *  session-open cwd is the provider's fallback question, not a claim.
   *
   *  `_cwd`, `_cwdVerified`, `_host` and `_user` are the VIEW of the
   *  domain-environment projection (lifecycle/domain-environment.ts): they
   *  always carry the ACTIVE domain's values, blanked over a lane gap —
   *  never ambient state, and never a suspended parent's values (ADR-0024
   *  §6, protocol §9). `_applyEnvironmentView` copies the projection's
   *  current view into these fields on every environment change. */
  private _cwdVerified = false
  /** Mirrors the projection view's own `isLocal` (nocx-9bpeq.16): which
   *  machine the ACTIVE DOMAIN's next command runs on, not whether this
   *  pane's own session was opened over ssh — a hand-typed `ssh host`
   *  flips this to false without touching `this.sshOpts`. The branch
   *  source (`_requestBranchAfterSettle`) must never ask across a domain
   *  it was told is remote (where/branch-source.ts's own remote-consent
   *  refusal, and — round 3 — the plainer reason that a remote domain's
   *  verified cwd is a path on a filesystem `git.open` cannot see). */
  private _isLocal = true
  /** The last cwd reported to the layout chain. A shell prints its prompt
   *  many times in one directory and every one of them arrives here, so the
   *  report is on CHANGE — otherwise sitting still would cost a write per
   *  prompt. */
  private _reportedCwd = ''
  /** True once the session's exit was observed — the tab is closing, and an
   *  origin that names this session would name a machine that is gone. */
  private _sessionExited = false
  readonly remoteBridgeSessionId: () => string | null
  private readonly _setRemoteBridgeSessionId: Setter<string | null>
  private _host = ''
  /** The ssh user of `_host` ('' for local shells) — the location line's
   *  `user@host`, from the same projection view. */
  private _user = ''
  /** This pane's own branch source (nocx-9bpeq.16, spec §3), built once
   *  from `hooks.createBranchSource` — null in an embedding with none.
   *  Disposed in `dispose()`. */
  private readonly branchSource: BranchSource | null
  /** Unsubscribe from the CURRENT session's home — torn down and
   *  re-registered whenever `_homeWiredSession` changes underneath it. */
  private _homeUnsub: (() => void) | null = null
  private _themeUnsub: (() => void) | null = null
  /** The session whose HOME SUBSCRIPTION is live (spec §3: "opened when the
   *  session first reports a verified cwd", not on every environment view).
   *  Null until then; reset to null on dispose only — a session change on
   *  one pane never happens without a fresh TerminalContent, so there is no
   *  rebind case to reset it for.
   *
   *  It is NOT the record of a successful `ensure`: a refused background
   *  open was once claimed as done here, before the call, so a pane whose
   *  first ask was refused never asked again and showed absolute paths for
   *  the life of the tab (nocx-3an1s.1.1). The claim that follows is about
   *  the CALL, and it is dropped when the call fails. */
  private _homeWiredSession: string | null = null
  /** The session with a `sessionHome.ensure` in flight, so a burst of
   *  environment views coalesces into one call while a retry is still
   *  possible — the source itself remembers no rejection, so this is only
   *  about not stacking calls on top of one that has not answered yet. */
  private _homeEnsurePending: string | null = null
  /** A command block's branch, by `BlockRecord.id` — recorded once, at
   *  the moment the block opens (spec §3: "a block records the branch
   *  the pane knew when the command was submitted and never updates it
   *  afterwards"). Keyed by id rather than a DOM attribute on `rec.el`
   *  because the freeze that settles a block REPLACES that element with
   *  a freshly built one (BlockManager._freezeCard) that carries no
   *  attribute of ours forward — `_onBlockFrozen` reads this map to
   *  restate the branch on the new element. */
  private readonly _blockBranch = new Map<number, string | undefined>()
  /** The `sessionId|cwd` pair the branch source was last asked about, so
   *  a re-render of the same verified cwd (a title change, an unrelated
   *  OSC 7 replay) does not reset its debounce on every environment view
   *  (spec §3: asked "when the verified cwd changes"). A settled block
   *  asks again unconditionally (`_requestBranchAfterSettle`) — the cwd
   *  string does not change when a `git checkout` moves the branch, so a
   *  key match here would swallow exactly the event that exists for. */
  private _branchRequestKey = ''
  /** The domain-scoped environment projection (bead nocx-u7uh.11): cwd,
   *  host, the tab title and the completion scope follow the ACTIVE domain.
   *  Created at session open (it needs the session facts to seed the lane
   *  tier), detached at dispose. */
  private env: DomainEnvironmentProjection | null = null
  private _bufferType: 'normal' | 'alternate' = 'normal'
  private nativeMode = false
  private _disposed = false
  private _pasteMenuDispose: (() => void) | null = null
  private mountAbortController: AbortController | null = null
  private resizeTimer: number | undefined
  /** Timestamp until which incoming data is the echo of a resize we sent. */
  private echoUntil = 0
  /** Whether the opening is over (see _settle). */
  private _settled = false
  private _settleTimer: number | undefined
  private host: PaneHost | null = null

  // ── Capability rail (nocx-mlm7) ────────────────────────────────────
  /** The resolved destination mode from the open ack
   *  (auto|raw|script|helper): the connection-scope default the capability
   *  control starts from. auto is the initial value because it is what an
   *  unanswered destination resolves to everywhere else (ADR-0033) — the
   *  ack is authoritative and arrives shortly, and a placeholder that
   *  disagreed with the cascade's default is the two-defaults defect that
   *  ADR closed on the backend. raw refuses every rewrite and remote
   *  write; helper allows the Tier-B binary. */
  private _policy: HostMode = 'auto'
  /** The session's integration status, as the backend keeps revising it
   *  (nocx-dvql). It replaced the open ack's one-shot shellIntegrationReason,
   *  which could not report the two failures that matter most because both
   *  arrive after the ack: a handshake that expires ten seconds in, and a
   *  channel lost mid-session. null means the session never asked for
   *  integration and there is nothing to say about it. */
  private get _integration(): SessionIntegrationChanged | null {
    return this._bind.integration
  }

  private set _integration(fact: SessionIntegrationChanged | null) {
    this._bind.integration = fact
  }
  /** The session handle's own `awaitsIntegration` — the open ack's field
   *  (nocx-ui8q6.6) for a session this pane opened, or the attach ack's same
   *  field (nocx-ty0hc) for one it reclaimed or reattached to. Either way it
   *  says whether THIS session has just entered the axis `starting`, read
   *  before `_integration` can hold a fact — the first
   *  session.integrationChanged arrives strictly after the ack (AD-7), so
   *  there is a gap in which `_integration` is still null and this is the
   *  only thing that says whether null means "not yet" or "not ever".
   *  Consulted by isAwaitingIntegration ONLY while `_integration` is null;
   *  once a fact exists this is ignored; and it is set fresh on every
   *  `_bindSession` call — first bind and rebind alike — so a reconnect's new
   *  session is never judged by the old one's answer. */
  private get _awaitsIntegration(): boolean {
    return this._bind.awaitsIntegration
  }

  private set _awaitsIntegration(value: boolean) {
    this._bind.awaitsIntegration = value
  }
  /** Human shell submits taken while the session is proving its shell's
   *  integration state, in the order the person made them (nocx-evj4b.1.6).
   *  Each held Enter accepted its line — the editor emptied its draft — so
   *  five submits during startup are five lines; they are delivered one by one
   *  when startup settles (a live prompt, or a conventional/lost outcome).
   *
   *  Each entry carries the TARGET it was typed for, not the target that
   *  happens to be active at release: a shell command does not become an
   *  assistant question because the person opened the Ask composer while the
   *  shell was still proving itself. */
  private get _deferredShellSubmissions(): HeldSubmission[] {
    return this._bind.held
  }
  /** True while the queue is being delivered. The release is one CHAIN, not a
   *  loop of independent submissions: no later fact may start a second chain
   *  beside it, or two lines could be in flight at once (sequence 2). */
  private get _releasingDeferredShellSubmissions(): boolean {
    return this._bind.releasing
  }

  private set _releasingDeferredShellSubmissions(value: boolean) {
    this._bind.releasing = value
  }
  /** Whether THIS session entered the integration axis at `starting` — the ack
   *  said so, or a `starting` fact arrived. Set fresh on every bind. It is what
   *  lets `_awaitsFirstPrompt` tell a session that has just proved itself and
   *  not yet published its first prompt from one that is integrated and merely
   *  replaying its status on a reattach. */
  private get _enteredIntegrationStartup(): boolean {
    return this._bind.enteredIntegrationStartup
  }

  private set _enteredIntegrationStartup(value: boolean) {
    this._bind.enteredIntegrationStartup = value
  }
  /** The subscription to that status, dropped on dispose. */
  private _integrationUnsub: (() => void) | null = null
  /** Backend block-row notification subscriptions for the current pane. */
  private _blockRowsUnsubs: Array<() => void> = []
  /** One stored-row read chain per entry, shared by viewport pages and refreshes.
   *  Growth during any read queues one follow-up; block.closed marks that
   *  follow-up final. `_ensureBlockRows` waits for the chain so a freeze sees
   *  the latest rows, and an older page cannot overwrite a newer refresh. */
  private readonly _blockRowsInFlight = new Map<string, Promise<void>>()
  /** At least one newer notification arrived during a read. This is state,
   *  not a debounce timer: the next read starts when the current one settles,
   *  so the final growth is not dropped. */
  private readonly _blockRowsRefreshPending = new Set<string>()
  /** The promise that includes a queued final read, for `_ensureBlockRows` to
   *  await after block.closed. It points at the same chain as `_blockRowsInFlight`. */
  private readonly _blockRowsFinalPending = new Map<string, Promise<void>>()
  /** The rows of a RESTORED block, which has no BlockRecord to hold them.
   *  They are also the record of which pages have arrived, so scrolling into
   *  an unloaded stretch asks only for what is missing (ADR-y45sp41c). */
  private readonly _restoredRows = new Map<string, StoredBlockRows>()
  /** ONE index from a block's entry id to the element that carries it. A
   *  restored command can be nested inside a turn's `.cmd-children`, and a
   *  live record's element is replaced at freeze; every door that needs a
   *  block — loader, refresh, revalidation, settle — asks here first. */
  private readonly _blockIndex = new Map<string, { element: HTMLElement; record?: BlockRecord }>()
  /** Transcript rank changes only when a top-level block is inserted,
   *  frozen into a replacement, or removed. Visibility stays a live read. */
  private readonly _rowReadOrder = new Map<HTMLElement, number>()
  private _rowReadOrderRoot: HTMLElement | null = null
  private _rowReadOrderObserver: MutationObserver | null = null
  private _rowReadOrderDirty = true
  /** Viewport demand arrived during a page or refresh. The chain's completion
   *  recomputes it rather than losing a scroll or replaying an obsolete window. */
  private readonly _blockRowsPagePending = new Set<string>()
  /** The scroll listener that fills lazy rows in as they become visible. */
  private _lazyScrollUnsub: (() => void) | null = null
  private _lazyScrollRaf: number | null = null

  /** The held-Stop settlement subscription (nocx-zas0d). It exists because
   *  `held` is an ACCEPTANCE the request cannot follow up on: whatever happens
   *  to the byte afterwards is said by session.signalUndelivered or not at
   *  all. */
  private _signalUndeliveredUnsub: (() => void) | null = null
  /** The launch-owned worker tool-surface result, independent of shell integration. */
  private _toolSurface: SessionToolSurfaceChanged | null = null
  private _toolSurfaceUnsub: (() => void) | null = null
  private _toolSurfaceNoticeDispose: (() => void) | null = null
  /** The subscription to the backend's "this pane's integration bundle was not
   *  copied" fact (nocx-1kejz.4), installed with the session and dropped with
   *  it. */
  private _publishFailureUnsub: (() => void) | null = null
  /** The ONE card that states that fact. A handle rather than a boolean because
   *  a later attempt that fails for a different cause REWORDS it: one pane, one
   *  statement, however many reconnects it took to get there (the bound
   *  nocx-z5lnt set for live output loss). */
  private _publishNotice: PublishNoticeHandle | null = null
  /** A card this person already closed for the CURRENT binding. Dismissal is
   *  "not now": the fact is replayed on a reattach and must not come back as
   *  though it were news. It resets with the session, like the recovery
   *  card's own flag. */
  private _publishNoticeDismissed = false
  /** The disposer for the mounted degraded-session card, when one is up. */
  private _noticeDispose: (() => void) | null = null
  /** The disposer for the pane's waiting statement, and the sentence it is
   *  standing in with. Null means the terminal grid is showing. ONE WRITER
   *  (`_syncPaneWaiting`) decides when it stands, because two facts produce
   *  it — the axis reading `starting` (nocx-ui8q6.1) and a re-establishing
   *  transport with no frame to paint (ALX-3211) — and two writers of one
   *  pane's surface is the defect this repository names most often. */
  private _paneWaitingDispose: (() => void) | null = null
  private _paneWaitingMessage: string | null = null
  /** The third state's card (nocx-k6p18.5), raised by a RESTORE rather
   *  than by a session: it is a fact about the blocks this pane read back,
   *  not about the pipe it is attached to now. */
  private _unreconciledNoticeDispose: (() => void) | null = null
  /** The pane the card mounts over. */
  private _paneTarget: HTMLElement | null = null
  /** The one surface for a pane whose session would not start (nocx-61bl1):
   *  the kit's danger band, above whatever content the pane already holds.
   *  Null until a start fails, and hidden rather than disposed on a retry, so
   *  a second failure restates the card instead of stacking a second one. */
  private _paneErrorCard: PaneErrorCardHandle | null = null
  /** A retry of the failed start is in flight. One press, one open: a second
   *  press while the first is still opening would ask the backend for a
   *  second shell on the same pane. */
  private _retryingStart = false
  /** The refusal the card is up for, as last stated by a bind that failed.
   *  Kept because a retry HIDES the card and can end without a session of its
   *  own — cancelled, or abandoned by the bind — and the pane must come back
   *  to the refusal it had rather than to a blank pane with no way forward
   *  (nocx-61bl1). */
  private _startFailure: { error: unknown; shown: string } | null = null

  get restoredOpenCancelled(): boolean {
    return this._startFailure?.error instanceof LocalNetworkWaitCancelled
  }
  /** The post-bind wiring has run (nocx-61bl1). One guard for one step, so a
   *  retry that binds cannot install the document's listeners a second time. */
  private _mountCompleted = false
  /** Per-pane command names, populated only from backend session effects. */
  readonly snapshotStore = new CommandSnapshotStore()
  /** The pane's cell model (nocx-zg3k3.2.8): the client's picture of the
   *  screen, fed by the session's screen frames — one per pane, created
   *  when the pane binds a session, fed by nothing else. */
  private _cellModel: CellModel | null = null
  /** WHICH SCREEN this pane is painting (nocx-djx1u). The pane paints one
   *  installed screen at a time, and a screen's life ends in a step of its
   *  own: a bind installs the next one, a loss or an attachment that falls
   *  away ends the current one with nothing to replace it yet. The running
   *  block's held rows are qualified by the generation they were measured on
   *  (`_rowsTheScreenPassed`), so a step that ends a screen releases them in
   *  the same instant, rather than by a timer or a flag of its own. */
  private _screenGeneration = 0
  /** The live region's painter (nocx-zg3k3.2.5): what a person SEES of the
   *  screen, drawing the model's revisions. Created at mount — the pane has
   *  a live region before it has a session — and fed by the one frame
   *  handler below. */
  private _painter: CellPainter | null = null
  private _selectionGesture: LiveSelectionGesture | null = null
  /** The surface element the painter paints into, held for disposal. */
  private _painterSurface: HTMLElement | null = null
  /** THE measuring authority the frozen blocks publish for (cell-fit.ts):
   *  one probe, one signature, shared with the freeze path. */
  private _cellFit: CellFit | null = null
  /** The frame batch: revisions can land several to a tick, and the DOM
   *  work is bounded to one painted state per animation frame — the latest
   *  revision, never an intermediate one nobody could have seen. */
  private _pendingPaint: ScreenSnapshot | null = null
  private _paintFrameHandle = 0
  /** The `baseRow` of the frame the grid was last painted from. The body's
   *  hold is taken against it, never against a fresher model: a frame that
   *  has been accepted but not painted is not on screen, and a hold taken
   *  from it paints rows the grid still shows (nocx-4y82c.1.1). */
  private _lastPaintedBaseRow: number | undefined
  /** The revision the grid was last painted from, for the one caller that has
   *  to tell "a frame is on screen" from "a frame was accepted": an anchor the
   *  backend publishes for a revision already painted places the block even
   *  though no frame follows it (nocx-peg8e.1.1). */
  private _lastPaintedRevision: number | undefined
  /** The live tier's scrollback surface (nocx-zg3k3.10.4): the rows above
   *  the live rectangle in a session with no shell integration. Created at
   *  mount beside the painter it shares its painter and its measuring
   *  authority with; bound to the page seam per session below. */
  private _liveHistory: LiveHistorySurface | null = null
  /** The committed columns of the last frame this pane applied, so a
   *  reflow — the one event that renumbers the emulator's history under
   *  the reader (ADR-0078) — is seen by the one watcher frames flow
   *  through. */
  private _paintedCols: number | null = null
  // ── The connection, from its one owner (ADR-ba6xet1b) ────────────────
  //
  // The pane DRIVES nothing about its connection. The store receives the
  // backend's pane.connection observations, folds them (connection-condition)
  // and answers the condition, the offer and the state; the mark and the head
  // draw that answer. What remains here is the pane's own input gate: a person
  // typing into a connection that is not usable sends nothing, and the head
  // that says why is the notice.
  private readonly _connectionStore: ConnectionStore
  private readonly _connectionClient: ConnectionClient
  private _connectionMark: ConnectionMark | null = null
  private _connectionHead: ConnectionHeadHandle | null = null
  /** Whether the START-ERROR card is up and holding the head back (nocx-54a3c).
   *  Not the same question as "the head is covered": the cover also answers the
   *  opening card of a slow open, and this is the one flag the reconciliation
   *  below is about. */
  private _startErrorCardUp = false
  /** Whether the opening card of a macOS Local Network wait is up. It holds the
   *  head back unconditionally — there is no action to offer while the retry
   *  loop is still trying — and it is a flag rather than a snapshot for the same
   *  reason the start-error card is: the loop's own `beginOpen()` is a store
   *  change, and a store change is what the reconciliation below runs on. */
  private _waitingCardUp = false
  private _connectionUnsub: () => void = () => undefined
  private _connectionCondition: ConnectionCondition = 'reachable'
  /** The last remote fact published to the tab (nocx-1el2h). Compared so a
   *  connection event that changes nothing does not repaint the strip. */
  private _publishedRemote = false
  private _openedUnsub: () => void = () => undefined
  /** The last far-helper axis this pane published to origin-following
   *  surfaces (ADR-727g63tr decision 2). The hook fires on a CHANGE of the
   *  axis, not on every observation: a heartbeat that carries the same
   *  state must not re-scope every panel, while a new backend instance or a
   *  real state/reason/action move must. The epoch deliberately does not
   *  participate — it is read fresh from the origin when an action needs
   *  it. */
  private _lastAxisKey = ''
  /** The session id whose screen seam this pane last installed, so a rebind
   *  removes that entry whatever `this.session` is at that instant. */
  private _boundSessionId: string | null = null
  /** Keys pressed while the connection is opening. They are held, not sent:
   *  the shell they belong to does not exist yet. On the first usable state
   *  they go in order; on a failure they are dropped with one line saying so
   *  (design §5.8, "Type-ahead"). */
  private _heldTypeAhead: SessionIntent[] = []
  /** The open order's `shown` half at the last observation. It is what tells
   *  the quiet swap (`plain` became `integrated`) from every other move — a
   *  reconnect, a re-attachment and an open answer each name their own session
   *  on their own path, and promoting on "a session I do not hold" alone would
   *  race all three (nocx-oalo1.8.4). */
  private _shownAttempt: string = 'none'
  /** The promoted session an adoption is in flight for, so one swap cannot
   *  start two binds. */
  private _promotingSession: string | null = null
  private _deferredSwapExit: { session: SessionHandle; exit: SessionExit } | null = null
  /** The quiet swap seen while the FIRST bind was still in flight (ALX-2174,
   *  nocx-oalo1.8.8). The transition is not consumed there: the pane has no
   *  session yet, so taking the proved shell then would be a second owner of
   *  the first adoption. It is remembered with the generation it was seen at
   *  and applied when that first bind lands. */
  private _pendingOpenOrder: { sessionId: string; generation: number } | null = null
  /** One refusal line per loss, not one per keystroke (nocx-oalo1.5.1). */
  private _inputRefusalAnnounced = false
  /** THE REFUSAL WHOSE METHOD QUESTION WAS ALREADY ASKED (nocx-oalo1.25).
   *  The refusal's own sequence, never the observation's epoch: a pane keeps
   *  its last refusal on every frame until a replacement shell is adopted, so
   *  the epoch moves while the question stays the same — and an epoch-keyed ask
   *  raised the dialog a second time after the person had just answered it.
   *  A genuinely new refusal carries a new sequence and is asked again. */
  private _reopenAskedFailure: number | null = null
  /** The question this pane is asking about that refusal, and the offer it was
   *  drawn from (nocx-oalo1.25). Held so the dialog can be closed when a newer
   *  fact makes it stale, and so its answer can press only the offer the person
   *  was actually shown. */
  private _reopenAsk: {
    failure: number
    endsShells: number
    abort: AbortController
    detach: () => void
  } | null = null

  /** What this pane looks like right now, for the wake diagnostic
   *  (wake-report.ts). Measurements only — nothing here decides or repairs,
   *  and nothing in the product may branch on it. */
  wakeObservation(): WakeObservation {
    const snapshot = this._cellModel?.current() ?? null
    const box = this._paneTarget?.getBoundingClientRect()
    return {
      paneId: this.pane.paneId,
      sessionId: this.session?.sessionId ?? null,
      bufferRows: snapshot?.rows.length ?? null,
      rendererLive: this._painter !== null,
      width: Math.round(box?.width ?? 0),
      height: Math.round(box?.height ?? 0),
      editorPresent: this.editor !== null,
      editorVisible: this.editor?.isVisible === true,
      connection: this._connectionCondition,
    }
  }

  /** What this pane currently says about reaching its host. Read-only, and
   *  the same value every surface draws — connection-condition.ts owns the
   *  derivation over the one observation, and this is the pane's answer from
   *  it. */
  connectionCondition(): ConnectionCondition {
    return this._connectionCondition
  }

  /** Whether this pane's connection is in the terminal `lost` state. */
  sessionLost(): boolean {
    return this._connectionCondition === 'lost'
  }

  /**
   * A RECONNECT'S OWN REFUSAL CAN BE THE METHOD QUESTION (nocx-oalo1.25).
   *
   * The press is a fresh open of the pane, and a fresh open of a host whose
   * helper use nobody has answered refuses with the connect-time ask. On the
   * FIRST open that ask arrives as the `open` RPC's refusal and the loop below
   * raises the dialog. A press has no such round trip to hang it on: the
   * backend registers the reopen, runs it, and reports the outcome on this
   * channel — so the same ask arrives as the pane's `shellFailure`, carrying
   * the same data.
   *
   * THE QUESTION BELONGS TO ONE REFUSAL, NOT TO ONE FRAME. The refusal stays on
   * every observation until a replacement shell is adopted (deliberately: the
   * way out must stay on screen while the retry is in flight), so it is
   * republished under a new epoch each time the pane binds again — and asking
   * per epoch put a second dialog in front of a shell the person had already
   * answered for. `sequence` is the refusal's own identity, minted by the
   * driver, so this asks once per refusal and once more only when the backend
   * names a new one.
   *
   * THE ANSWER BELONGS TO THE QUESTION THAT ASKED IT. Its dialog may outlive
   * the refusal — the connection can come back and open a shell while the
   * person is still reading — so the answer presses only while the same refusal
   * still stands, and only the offer it was drawn from. A late answer that
   * found a different action would otherwise press a button nobody was looking
   * at, which on a stalled connection ends the shells that appeared meanwhile.
   */
  private _maybeAskForTheReopensMethod(observation: PaneConnection | null): void {
    const failure = observation?.shellFailure
    const ask = helperConsentAskFromData(failure?.data)
    if (failure === undefined || ask === null) {
      // The refusal is gone: the attempt it ended is over, so the next one is
      // a new question rather than a stale answer waiting to be applied.
      this._reopenAskedFailure = null
      this._endReopenAsk()
      return
    }
    if (this._reopenAskedFailure === failure.sequence) return
    const offer = this._connectionStore.offer()
    if (offer === null || this.hooks.onHelperConsentAsk === undefined) return
    this._endReopenAsk()
    this._reopenAskedFailure = failure.sequence
    const abort = new AbortController()
    const mountSignal = this.mountAbortController?.signal
    const forward = (): void => abort.abort()
    if (mountSignal !== undefined) {
      if (mountSignal.aborted) return
      mountSignal.addEventListener('abort', forward, { once: true })
    }
    const question = {
      failure: failure.sequence,
      endsShells: offer.endsShells,
      abort,
      detach: () => mountSignal?.removeEventListener('abort', forward),
    }
    this._reopenAsk = question
    const answer = this.hooks.onHelperConsentAsk(ask, abort.signal)
    void answer.then((given) => {
      // The question was closed under this answer: a newer fact made it stale,
      // and an answer to a question nobody is asking must not act.
      if (this._reopenAsk !== question) return
      this._reopenAsk = null
      question.detach()
      if (given === null) return
      // The same refusal, and the same action the dialog was drawn from. A
      // different one means the pane has moved on and this answer is history.
      const now = this._connectionStore.current()?.observation.shellFailure
      const standing = this._connectionStore.offer()
      if (now?.sequence !== question.failure) return
      if (standing === null || standing.endsShells !== question.endsShells) return
      this._connectionHead?.note(given.note ?? null)
      void this.pressReconnect()
    })
  }

  /** End the question this pane is asking, if any: the refusal it belongs to
   *  has been replaced or is gone, so the dialog must not answer for it. */
  private _endReopenAsk(): void {
    const question = this._reopenAsk
    this._reopenAsk = null
    if (question !== null) {
      question.detach()
      question.abort.abort()
    }
  }

  /**
   * THE QUIET HALF OF THE OPEN ORDER (design §5.2; nocx-oalo1.8.4).
   *
   * A proved integrated shell the person never typed into becomes the pane's,
   * and the plain one is closed behind it. The backend sends no open answer for
   * this swap: it adopts the shell on the pane's binding (`AdoptSession`) and
   * publishes the attempt that says so. So the pane reads the observation — the
   * shown shell moved from `plain` to `integrated` — and takes that session the
   * way any other unowned shell is taken: the live inventory names it, the
   * claim attaches it, and the bind that follows is the same
   * `_bindSession('rebind')` a `pane.opened` runs. That is why the scrollback
   * stays and only the session's own wiring is replaced.
   *
   * ONLY THAT TRANSITION IS A SWAP. `candidate: ready` is a shell kept for a
   * press (the person typed), and an open answer or a `pane.opened` names its own
   * session, so neither may be adopted here.
   */
  private _promoteOpenOrderCandidate(observation: PaneConnection | null): void {
    const shown = observation?.attempt.shown ?? 'none'
    const swapped = this._shownAttempt === 'plain' && shown === 'integrated'
    // A PANE WITH NO SESSION HAS A BIND IN FLIGHT and will adopt the shell the
    // open answered with; taking it here would be the second owner of one
    // adoption (AD-8). AND THE TRANSITION IS NOT CONSUMED: the first bind may
    // complete after this observation, and the proof it must then apply is the
    // same move. Keeping `_shownAttempt` at `plain` until a session exists is
    // what lets the deferred decision see it (ALX-2174).
    if (swapped && (this.session === null || (this._typedSSHOpening && !this._parkedLocal))) {
      if (observation !== null && observation.sessionId !== undefined) {
        this._pendingOpenOrder = {
          sessionId: observation.sessionId,
          generation: observation.generation,
        }
      }
      return
    }
    this._pendingOpenOrder = null
    this._shownAttempt = shown
    if (!swapped || observation === null) return
    const sessionId = observation.sessionId
    if (sessionId === undefined || this.session === null) return
    if (this.session.sessionId === sessionId || this._promotingSession !== null) return
    this._promotingSession = sessionId
    void this._adoptPromotedShell(sessionId).finally(() => {
      this._promotingSession = null
      const deferred = this._deferredSwapExit
      this._deferredSwapExit = null
      if (deferred !== null && this.session === deferred.session && !this._disposed) {
        this._handleSessionExit(deferred.session, deferred.exit)
      }
    })
  }

  /** Apply the quiet swap a first bind deferred (ALX-2174, nocx-oalo1.8.8).
   *
   *  The observation that carried the transition may have been the last one:
   *  a pane whose open answered `plain` and whose proved candidate followed
   *  while the bind was in flight would otherwise keep the plain shell for
   *  ever. Only the SAME move is applied — the stored generation refuses a
   *  decision that belongs to a binding the pane has left. */
  private _resumePendingOpenOrderSwap(): void {
    const pending = this._pendingOpenOrder
    if (pending === null || this.session === null) return
    const current = this._connectionStore.current()?.observation ?? null
    if (current === null) return
    if (current.sessionId !== pending.sessionId || current.generation < pending.generation) return
    this._pendingOpenOrder = null
    this._promoteOpenOrderCandidate(current)
  }

  /** Take the shell a quiet swap adopted. The inventory is the only place that
   *  names a session's identity and the offset its bytes resume at, which is
   *  why the claim starts there rather than with a bare id. */
  private async _adoptPromotedShell(sessionId: string): Promise<void> {
    const shown = this.session
    try {
      const inventory = await this.client.listLiveSessions()
      if (this._disposed || this.session !== shown || shown === null) return
      const entry = inventory.find(
        (session) => session.sessionId === sessionId && session.paneId === this.pane.paneId,
      )
      if (entry === undefined) {
        await this._restoreIfLocalIsActive(shown, inventory)
        return
      }
      // The open answer may have won the race and bound this very session.
      if (this.session?.sessionId === sessionId) return
      const handle = await this.client.reclaimSession(entry)
      if (this._disposed || this.session !== shown) {
        if (this.session?.sessionId !== handle.sessionId) handle.detach()
        return
      }
      const outcome = await this._bindSession(new AbortController().signal, 'rebind', handle, false)
      if (outcome !== 'bound') return
      // Keys held for this pane belong to the shell that is now on screen; the
      // bind's own wiring published nothing, so the flush is asked for here.
      this._applyTypeAhead(this._connectionCondition)
    } catch (err) {
      if (shown !== null && (await this._restoreIfLocalIsActive(shown))) return
      // A swap the pane could not take is not a lost shell: the plain one is
      // still on screen and the head keeps saying what it says. One line in the
      // log names the session, and nothing is invented for the person.
      log.warn('nocx: the proved shell behind the plain one could not be adopted', {
        pane: this.pane.paneId,
        session: sessionId,
        error: err instanceof Error ? err.message : String(err),
      })
    }
  }

  /**
   * Restate the one observation to every surface that draws it (design §5.1's
   * "status fold").
   *
   * The store is the only subscriber; this is the pane's reaction to a new
   * observation, and it touches no fact of its own. The corner mark, the tab,
   * the pane's own agent indicator and the input gate all read the same fold,
   * so they cannot disagree about whether a host is answering.
   */
  private _publishConnectionState(): void {
    const observation = this._connectionStore.current()?.observation ?? null
    const previous = this._connectionCondition
    this._connectionCondition = this._connectionStore.condition()
    // A usable connection is a new loss's beginning, so the one refusal line
    // is available again.
    const state = observation?.transport.state
    const bridgeUnavailable = this._connectionCondition === 'lost' || state === 'reconnecting'
    if (bridgeUnavailable) {
      this._bind.panels.abort()
    } else if (
      !this._disposed &&
      !this._sessionExited &&
      (state === 'connected' || state === 'plain' || state === 'unknown') &&
      this._bind.panels.signal.aborted
    ) {
      this._bind.panels = new AbortController()
    }
    // `unknown` is a live shell whose transport nobody confirmed (nocx-btsii),
    // so it is as usable as the other two: the process exists and takes input.
    if (state === 'connected' || state === 'plain' || state === 'unknown')
      this._inputRefusalAnnounced = false
    this._connectionMark?.set(observation, this._connectionCondition)
    // THE CARD'S OTHER END (nocx-ygfkq): the observation that says `plain` may
    // arrive after the integration fact raised the card — the RPC and
    // `pane.connection` travel separately — so the suppression above is
    // repeated where the answer finally lands. One question, one answer:
    // the card goes when the head says why it must not be there.
    if (state === 'plain') this._dropIntegrationNotice()
    // THE PANE'S OWN STATEMENT OF THE SAME WAIT (ALX-3211): an observation is
    // the only thing that says a transport went from carrying a shell to
    // re-establishing it, so this is where the pane asks whether it still has
    // a frame to draw. It never paints anything by itself.
    this._syncPaneWaiting()
    this.hooks.onConnectionConditionChange?.(this._connectionCondition)
    this._publishTabMark()
    this._publishAxisChange(observation)
    this._syncRemoteBridgeSession()
    // INPUT QUEUED FOR THE OLD ANSWER MUST NOT OUTLIVE THE CONNECTION'S
    // (task 5.1's ordering defect): an outstanding intent can resolve after
    // the gate has closed, and the loop would present what still sits behind
    // it. Dropping the queue with its epoch is what makes the drain stop.
    if (this._connectionGate() === 'drop') {
      this._discardQueuedIntents()
      this.session?.cancelPendingIntents()
    }
    this._maybeAskForTheReopensMethod(observation)
    // A failed candidate cannot prove the prompt promised to startup submits.
    // The plain shell stays, so no integration verdict or rebind will settle them.
    if (this._bind.phase === 'live' && this._plainCandidateFailed()) {
      this._settleDeferredShellSubmissions()
    }
    this._promoteOpenOrderCandidate(observation)
    this._applyTypeAhead(previous)
    if (this._connectionGate() === 'send') void this.drainSessionCallQueue()
  }

  /** Tell origin-following surfaces that the helper axis moved. The key
   *  names every field a surface may branch on — the backend instance (a
   *  replacement coordinator republishes the same state under a new one),
   *  the state, the reason and the action — and nothing a surface must not
   *  wake for (the epoch, the transport's own stage).
   *
   *  THE EPOCH IS NOT ONE OF THEM (ALX-1019). It belongs to the press, not to
   *  the snapshot: the axis's one action reads it from the pane's
   *  ConnectionStore at the moment of the press, as the head already did.
   *  Publishing it here made every quality sample wake the origin surfaces,
   *  and the Git panel then treated the wake as a new open context. */
  private _publishAxisChange(observation: PaneConnection | null): void {
    const helper = observation?.helper
    if (observation === null || helper === undefined) {
      if (this._lastAxisKey === '') return
      this._lastAxisKey = ''
      this.hooks.onActiveOriginChange?.()
      return
    }
    const reason = 'reason' in helper ? helper.reason : ''
    const key = `${observation.instanceId}:${observation.connectionId}:${helper.state}:${reason}:${helper.action}`
    if (key === this._lastAxisKey) return
    this._lastAxisKey = key
    // THE HELPER JUST STARTED SERVING: a home the source refused while the
    // axis was starting is now readable, and nobody pressed anything to make
    // that true. Ask again so the prompt line shortens to `~` without a `cd`
    // (m3) — the ask is `_ensureHome`'s, so the two triggers cannot drift.
    if (helper.state === 'serving') this._ensureHome()
    this.hooks.onActiveOriginChange?.()
  }

  private _typedSSH: TypedSSHPlan | null = null
  private _typedSSHOpening: AbortController | null = null
  private _typedSSHPlainAction: (() => void) | null = null
  private _typedSSHPlainPressed = false

  private _parkedLocal: {
    handle: SessionHandle
    ref: NonNullable<OpenAnchor['park']>
  } | null = null

  /** Bind a resolved hosted open in the current pane. Its acknowledgement
   * commits the server's switch, so a refused open leaves the local binding
   * usable. The connection client continues to own how the shell opens. */
  async openHostedOverLocal(
    open: (size: SessionSize, anchor: OpenAnchor) => Promise<SessionHandle>,
    typed?: TypedSSHPlan,
  ): Promise<boolean> {
    const local = this.session
    if (this._disposed || !local || this._parkedLocal || this.sshOpts) return false
    const ref = local.paneRef()
    if (!ref) return false
    let remote: SessionHandle
    try {
      remote = await open(this._reportedSize(), { paneId: this.pane.paneId, park: ref })
    } catch (error) {
      if (typed === undefined && !this._disposed && this.session === local) {
        this._connectionStore.beginOpen()
      }
      throw error
    }
    if (this._disposed || this.session !== local) {
      if (this._disposed && !this._disposeEndsSession) remote.detach()
      else remote.close()
      return false
    }
    local.parkPane()
    this._parkedLocal = { handle: local, ref }
    this._typedSSH = typed ?? null
    this._publishRemote()
    // A REBIND THAT BINDS NOTHING LEAVES THE PANE A LOCAL ONE (nocx-1el2h).
    // The typed plan and the tab's remote mark are stated BEFORE the bind —
    // the head and the composer need them while it is in flight — so a bind
    // that refuses or throws must take them back, or the shell that is still
    // local is drawn as an ssh pane for the rest of this tab's life.
    let outcome: 'bound' | 'uncertain' | 'no-channel' | 'aborted'
    try {
      outcome = await this._bindSession(new AbortController().signal, 'rebind', remote)
    } catch (error) {
      this._withdrawTypedSSH()
      throw error
    }
    if (outcome !== 'bound') this._withdrawTypedSSH()
    return outcome === 'bound'
  }

  /** Undo the remote claim a hosted open stated before its bind (nocx-1el2h):
   *  the pane is on its own machine again, and the tab says so. */
  private _withdrawTypedSSH(): void {
    if (this._typedSSH === null) return
    this._typedSSH = null
    this._publishRemote()
  }

  private async _restoreIfLocalIsActive(
    remote: SessionHandle,
    inventory?: readonly LiveSession[],
  ): Promise<boolean> {
    const parked = this._parkedLocal
    if (parked === null || this.session !== remote || this._disposed) return false
    try {
      const entries = inventory ?? (await this.client.listLiveSessions())
      if (this._parkedLocal !== parked || this.session !== remote || this._disposed) return false
      const { ref } = parked
      const active = entries.some(
        (entry) =>
          entry.paneId === this.pane.paneId &&
          entry.sessionId === ref.sessionId &&
          entry.instanceId === ref.instanceId &&
          entry.sessionEpoch === ref.sessionEpoch,
      )
      if (!active) return false
      remote.forgetEndedSession()
      this._restoreParkedLocal(ref)
      return true
    } catch (err) {
      log.warn('nocx: could not read the pane’s active session', { error: String(err) })
      return false
    }
  }

  private _restoreParkedLocal(restored: NonNullable<OpenAnchor['park']>): void {
    const parked = this._parkedLocal
    const matches = (ref: NonNullable<OpenAnchor['park']>): boolean =>
      ref.sessionId === restored.sessionId &&
      ref.instanceId === restored.instanceId &&
      ref.sessionEpoch === restored.sessionEpoch
    if (parked ? !matches(parked.ref) : this._sessionExited) return

    this._discardConnectionTypeAhead()
    this._parkedLocal = null
    if (this._typedSSH !== null) {
      this._typedSSH = null
      this._connectionHead?.dispose()
      this._connectionHead = null
      this._publishRemote()
    }
    const hadFocus = this._active && this._paneTarget?.contains(document.activeElement)
    const bind = this._bind
    const signal = new AbortController().signal
    this._sessionExited = true
    this._syncRemoteBridgeSession()
    this.session?.cancelPendingIntents()
    this._connectionStore.beginOpen()
    const restore = async (): Promise<void> => {
      let local: SessionHandle
      if (parked) {
        local = parked.handle
      } else {
        // Another window may have reclaimed the foreground SSH session.
        const entry = (await this.client.listLiveSessions()).find(matches)
        if (this._disposed || this._bind !== bind) return
        if (!entry) throw new Error('The restored session is unavailable')
        local = await this.client.reclaimSession(entry)
        if (this._disposed || this._bind !== bind) {
          local.detach()
          return
        }
      }
      // A preset binds synchronously. Seat the pane's callbacks before the
      // attach response releases the snapshot and authenticated prompt facts.
      if ((await this._bindSession(signal, 'rebind', local)) !== 'bound') return
      if (this._disposed || this.session !== local) return
      if (parked && (await local.resumePane(this._reportedSize())) !== 'resumed') {
        throw new Error('The restored session could not be attached')
      }
      if (hadFocus && this._active && this.session === local && !this._disposed) this.focus()
    }
    void restore().catch((error: unknown) => {
      if (this._disposed) return
      log.warn('nocx: could not restore the pane’s local session', { error: String(error) })
      this._showInventoryOffer(
        t('connection.restoreLocalFailed', 'Could not reattach the local shell.'),
      )
    })
  }

  /** A replacement is an open answered by notification. Register and wire it
   * synchronously, before the socket can deliver its first frame. */
  private _adoptReplacement(result: OpenResult, newShell: boolean, replayFrom: number): void {
    if (this._disposed) return
    // The stream's own resume point rides the answer (AD-9): a taken-back
    // shell continues where this machine's recording ends, and the client's
    // cursor has to be that number or its acks name bytes nobody sent.
    const session = this.client.adoptOpen(result, this._reportedSize(), {
      takenBack: !newShell,
      replayFrom,
    })
    // THE DIVIDER IS THE BACKEND'S ANSWER, NOT A GUESS (design §5.4). A pane
    // that took its running shell back re-adopts the SAME host session and its
    // process never ended, so a boundary line above it would be a claim the
    // product cannot support. newShell is true only when a replacement shell
    // was really opened, which is the one case where the previous shell may
    // still be running on its host.
    if (newShell) this.scrollback?.blockManager.markReconnected()
    void this._bindSession(new AbortController().signal, 'rebind', session, !newShell)
      .then((outcome) => {
        // A SESSION IS THE END OF THE START FAILURE (nocx-54a3c): the card said
        // the terminal did not start, and it did. `Open with plain ssh` arrives
        // HERE and nowhere else — Retry clears the card before its own bind —
        // so a recovery this way used to leave the red band over a working
        // terminal and, once the transport left `failed` and the offer went
        // with it, the head reconcealed behind it.
        if (outcome === 'bound') this._settleStartErrorOnBind()
      })
      .catch((err: unknown) => {
        log.warn('nocx: the replacement session could not be adopted', {
          pane: this.pane.paneId,
          session: result.sessionId,
          error: err instanceof Error ? err.message : String(err),
        })
      })
  }

  /** The type-ahead rule (design §5.8): held while the connection opens, sent
   *  in the order typed once a shell is usable, and dropped with one line if
   *  the connection fails first. Nothing is ever sent while a person is being
   *  asked for something — those keys belong to the prompt that asked. */
  private _applyTypeAhead(previous: ConnectionCondition): void {
    const observation = this._connectionStore.current()?.observation
    const state = observation?.transport.state
    if (
      observation?.shellFailure !== undefined ||
      state === 'failed' ||
      state === 'ended' ||
      this._connectionCondition === 'lost'
    ) {
      this._discardConnectionTypeAhead()
      return
    }
    if (state === 'waiting_person' && previous !== 'lost') {
      // The question owns the keyboard while it waits for its answer.
      this._heldTypeAhead = []
      if (this._typedSSHOpening && this._heldRaw) this._heldRaw.keys = []
      return
    }
    if (this._typedSSHOpening || this._heldTypeAhead.length === 0) return
    const intended =
      observation?.sessionId !== undefined && this.session?.sessionId === observation.sessionId
    const verdictSettled = this._typedSSH
      ? this._typedSSHInputReady()
      : !this._bind.awaitsIntegration || this.lifecycle.state.kind === 'prompt_ready'
    if (
      (state === 'connected' || state === 'plain' || state === 'unknown') &&
      intended &&
      verdictSettled
    ) {
      const held = this._heldTypeAhead
      this._heldTypeAhead = []
      this._releaseTypeAhead(held)
    }
  }

  private _discardConnectionTypeAhead(): void {
    const held = this._typedSSHOpening ? this._heldRaw : null
    if (this._heldTypeAhead.length === 0 && !held?.keys.length) return
    this._heldTypeAhead = []
    if (held) held.keys = []
    showToast({
      level: 'warning',
      message: t(
        'connection.typedNotSent',
        'The connection ended before your keys could be sent. Nothing was delivered.',
      ),
    })
  }

  private _typedSSHInputReady(): boolean {
    const observation = this._connectionStore.current()?.observation
    // The backend publishes running before it acknowledges a composer
    // submission. Its command bytes still need to pass through this gate.
    return (
      this.session !== null &&
      observation?.sessionId === this.session.sessionId &&
      (this.lifecycle.state.kind === 'prompt_ready' ||
        this.lifecycle.state.kind === 'running' ||
        this._integration?.status === 'conventional' ||
        (observation.attempt.shown === 'plain' &&
          !isAwaitingIntegration(this._integration, this._awaitsIntegration)))
    )
  }

  /**
   * Deliver held keys to where they now belong (design §5.8): the composer
   * draft for an integrated shell, the shell's stdin for a raw one. A key that
   * is not text takes the same path it always would — only typing is placed.
   */
  private _releaseTypeAhead(held: SessionIntent[]): void {
    const integrated = this.lifecycle.state.kind === 'prompt_ready'
    if (integrated && this.editor !== null) {
      let typed = ''
      for (const intent of held) {
        if (intent.kind === 'text' || intent.kind === 'paste') typed += intent.payload
        else if (intent.kind === 'key' && intent.payload.length === 1) typed += intent.payload
        else if (this._typedSSH === null || intent.kind !== 'key' || intent.payload !== 'enter') {
          this.sendIntent(intent)
        }
      }
      if (typed !== '') this.editor.insertText(typed)
      return
    }
    for (const intent of held) this.sendIntent(intent)
  }

  /** What an intent may do at this moment, from the backend's own state. */
  private _connectionGate(): 'send' | 'hold' | 'drop' {
    if (this.sshOpts === undefined && this._typedSSH === null) return 'send'
    const observation = this._connectionStore.current()?.observation
    // A CONNECTED TRANSPORT WITH NO SHELL TAKES NO INPUT: the backend said the
    // shell failed and there is nothing to write to until its retry succeeds.
    if (observation?.shellFailure !== undefined) return 'drop'
    const state = observation?.transport.state
    if (state === undefined) {
      // No observation yet. A pane with a handle has a shell the client is
      // attached to — the backend's first observation is on its way, and
      // holding keystrokes until it lands would type into a buffer nobody
      // asked for. A pane with NO handle is still opening: keys are held.
      return this.session === null || this._typedSSH !== null ? 'hold' : 'send'
    }
    switch (state) {
      // A LIVE SHELL WHOSE TRANSPORT NOBODY CONFIRMED (nocx-btsii) TAKES INPUT,
      // with the three states a working connection has. The process exists —
      // the daemon kept it and this pane is attached to it — and what is
      // missing is a fact about what carries it, not the shell. Holding here
      // would freeze a pane somebody is using.
      case 'unknown':
      case 'connected':
      case 'plain':
      case 'stalled':
        return this._typedSSH !== null && !this._typedSSHInputReady() ? 'hold' : 'send'
      case 'opening':
        return 'hold'
      case 'waiting_person':
      case 'reconnecting':
      case 'failed':
      case 'ended':
        return 'drop'
    }
  }

  /** Whether this pane has a session it may send to. The attachment card is
   *  gone (task 5.5): a session exists or it does not, and the connection's own
   *  state says whether it is usable. */
  private get _hasUsableSession(): boolean {
    if (this.session === null) return false
    return this._connectionGate() !== 'drop'
  }

  /** Restate "this session is on another machine" to the tab, when it moved.
   *  THREE things make it true — a pane opened as an SSH connection, a
   *  hand-typed `ssh` that has taken the pane, and a pane that WALKED onto a
   *  remote host by any other route (`ssh` typed into a subshell or a script,
   *  a plain-OpenSSH fallback where no typed plan is held) — so the answer is
   *  derived in ONE place and republished at each transition (nocx-1el2h).
   *
   *  The host is the part the first two cannot see: `_applyEnvironmentView`
   *  publishes when the active domain reports one, and that is the only fact
   *  that says where a pane that never became a managed connection now is.
   *
   *  This is NOT the answer `activeOrigin()` gives: that one's `kind` says how
   *  the session was OPENED and must never be inferred from the host. This
   *  one answers what the tab's server mark draws — where the session is now. */
  private _publishRemote(): void {
    const remote = this.sshOpts !== undefined || this._typedSSH !== null || this._host !== ''
    if (remote === this._publishedRemote) return
    this._publishedRemote = remote
    this.hooks.onRemoteChange?.(remote)
  }

  /** The tab's warning mark, from ONE place.
   *
   *  Three facts want that mark — the session is lost, the host has stopped
   *  answering, the shell integration degraded — and it is a single boolean
   *  with a label. Before this it had two write sites and no arbiter, and the
   *  lost state won only by declaring itself terminal and making every other
   *  writer check a flag. Two writers of one value is the defect AGENTS.md
   *  names most often; this is the arbiter, and the order below is the whole
   *  of it.
   *
   *  The order is not preference. A lost session is TERMINAL and outranks
   *  everything. An unreachable host outranks a degraded integration because
   *  it makes it moot: a shell whose host is not answering is not degraded,
   *  it is unreachable, and offering the integration remedy would send a
   *  person to fix a shell they cannot currently talk to. A SLOW host says
   *  nothing here at all — the corner mark says it, and a tab strip that
   *  warned about latency would cry wolf. */
  private _publishTabMark(): void {
    // THE CONNECTION'S MARK COMES FROM ITS ONE FOLD, and it outranks the
    // integration axis: a shell whose host is gone is not degraded, it is
    // lost, and offering an integration remedy would send a person to fix
    // something they cannot currently talk to. A SLOW host says nothing here
    // at all — the corner mark says it, and a tab strip that warned about
    // latency would cry wolf.
    const warning = connectionWarning(this._connectionStore.current()?.observation ?? null)
    if (warning !== null || this._connectionCondition === 'lost') {
      this.hooks.onWarningChange?.(true, warning?.label ?? 'Connection lost')
      return
    }
    this.hooks.onWarningChange?.(this._degraded, this._degradedLabel)
  }
  /** Which shells this machine has been told to stop raising cards for.
   *  Renderer presentation state — "has this person answered for this
   *  shell" — so it lives in localStorage rather than behind an RPC, and it
   *  survives a restart, which the clipboard banner's run-scoped suppression
   *  does not. Nothing else is remembered: a card the user merely closed is
   *  raised again by the next session (nocx-wfxz). */
  private readonly _silencedShells = new IntegrationSilenceStore(safeSilenceStorage())
  /** The reasons THIS tab has already raised a card for and the user has
   *  closed. In memory and per tab, which is the scope the persistent record
   *  deliberately does not cover: the next session asks again, but a status
   *  republished on this session — a reconnect re-announcing what it already
   *  said — must not push a card the user just closed back up. */
  private readonly _closedReasons = new Set<string>()
  /** The observed shell state (one of three independent axes). */
  private _shellState: ShellState = 'unsupported'
  /** The current input presentation. */
  private _presentation: InputPresentation = 'terminal'
  /** Whether an integration attempt failed. */
  private _integrationFailed = false
  /** Per-destination consent for in-band integration (nocx-atyf.3).
   *  Session-scoped: a hand-typed ssh to a host the user consented to
   *  integrates silently for the rest of this tab. */
  /** The environment degraded or became uncertain — integration declined at
   *  open, or markers stopped on an integrated session the user did not
   *  latch native. Tab chrome renders at most this mark. */
  private _degraded = false
  /** What the mark currently says, so a change of reason repaints it. */
  private _degradedLabel = ''

  // ── Title composition ────────────────────────────────────────────────
  // Title = programTitle || runningCommandTitle || cwdTitle (no
  // placeholder — nocx-83a). Computed here so the host receives the
  // final string. The running command is the LEDGER's current running
  // record — the app-owned submit (ADR-0024 §5) completed by the
  // authenticated attempt; no new stream source is invented for it.
  private programTitle = ''
  private cwdTitle = ''
  /** The ledger record whose program cleared its title on the way out
   *  (an OSC 0/2 with an EMPTY string, tabs.ts): the running-command
   *  source must not resurrect a name the program just cleared. */
  private _clearedCommandId: number | null = null

  // Grid dimensions computed from the last authoritative viewport and
  // accepted frame metrics. PTY resize policy lives with this content.
  // The first frame has no measured geometry yet; open a valid default grid
  // and replace it with the backend-accepted painter geometry after that frame.
  cols = 80
  rows = 24

  /** This tab's link surfaces (terminal-links/): the scrollback's click
   *  listeners, the live grid's link policy and its armed-link hover. */
  private _detachLinks: TerminalLinksHandle | null = null
  private readonly _readyPromise: Promise<boolean>
  /** The drop gesture's detach, held for dispose. */
  private _dropDetach: (() => void) | null = null
  /** Whether the reclaim of a live session has already been tried — see
   *  adoptLiveSession. Reset only by the person's own retry (nocx-3an1s.1.5):
   *  an answer nobody gave does not consume the pane's one attempt. */
  private _adoptAttempted = false
  /** This pane is mounted with no session because its adoption could not be
   *  decided (LiveSessionUncertainError). It is what tells the attach card's
   *  retry which question to ask again — and what keeps the pane from opening
   *  a replacement shell. */
  private _pendingAdoption = false
  private _inventoryRetrying = false
  private _disposeEndsSession = false
  private _inventoryOffer: SessionInventoryOfferHandle | null = null

  /** This pane's files binding, opened on the FIRST upload and reused. A
   *  terminal does not need one to run, so it is not opened at mount: a
   *  binding is a provider, a pooled SSH reference and a watch set, and a
   *  tab nobody ever drops on should hold none of them. */
  private _uploadBinding: string | null = null
  private _uploadBindingInFlight: Promise<string | null> | null = null
  private _readyResolve!: (value: boolean) => void

  constructor(
    private readonly client: WSClient,
    /** The renderer-minted per-pane identity and its row's readiness
     *  (nocx-tsajw, nocx-rtg0.29): minted once per pane by PaneManager,
     *  never reused, carried on lifecycle history so the backend scopes
     *  pending captures to this pane, and on `open` so every block this
     *  session records anchors on it. The identity replaced a bare string
     *  so readiness cannot be forgotten at a construction site. */
    private readonly pane: PaneIdentity,
    private readonly clipboard: ClipboardAccess,
    private readonly gate: ClipboardGate,
    private readonly banner: ClipboardBanner,
    /** The profile/alias source for the completion host provider and the
     *  connection-offer flows. Null when unavailable (tests, raw-mode-only
     *  contexts). */
    private readonly profileClient: ProfileClient | null,
    private readonly onTooltipChange: (tooltip: string) => void,
    private readonly sshOpts?: {
      profileId: string
      host: string
      user?: string
      port?: number
      /** The saved connection's own display name, when the person gave it one
       *  (nocx-ouru5.1.2). It names the tab and the composer's place line
       *  beside the host; absent keeps the host alone. */
      name?: string
      restore?: boolean
    },
    /** The optional host callbacks, NAMED. They used to be four trailing
     *  positional parameters, and a caller that skipped the middle two put
     *  onSetupVault into the onAdoptabilityChange slot — so on a local tab
     *  the picker's "set up the vault" row answered Enter by calling
     *  nothing, and nothing could have caught it: every one of them is an
     *  optional function, so every misalignment type-checks. */
    private readonly hooks: TerminalContentHooks = {},
  ) {
    super()
    const [remoteBridgeSessionId, setRemoteBridgeSessionId] = createSignal<string | null>(null)
    this.remoteBridgeSessionId = remoteBridgeSessionId
    this._setRemoteBridgeSessionId = setRemoteBridgeSessionId
    this._readyPromise = new Promise<boolean>((resolve) => {
      this._readyResolve = resolve
    })
    // Built once, here, never re-created: "per pane" (spec §3) means for
    // the life of this TerminalContent, not per session it happens to
    // hold. The composer hears every change for as long as the pane
    // exists; a block hears none of them (see `_onBranchChanged`).
    this.branchSource = hooks.createBranchSource?.() ?? null
    this.branchSource?.subscribe((branch) => this._onBranchChanged(branch))
    // The one subscriber of pane.connection (ADR-ba6xet1b). Per pane, because
    // the contract is keyed by the pane's durable id and an observation about
    // another pane is not this pane's business; the dispatcher is shared, so
    // this costs one listener among many.
    this._connectionStore = new ConnectionStore(this.client.dispatcher, this.pane.paneId, () =>
      this.client.backendInstanceId(),
    )
    this._connectionClient = new ConnectionClient(this.client)
    this._connectionUnsub = this._connectionStore.onChange(() => {
      this._publishConnectionState()
      // The offer can arrive AFTER the start-error card mounted (nocx-54a3c):
      // the refusal and the observation race on one socket, and the surface
      // that carries the action is the one that states the failure.
      this._yieldRefusalToTheHead()
      this._reconcileHeadCover()
    })
    this._openedUnsub = this._connectionStore.onOpened(({ open, newShell, replayFrom }) =>
      this._adoptReplacement(open, newShell, replayFrom),
    )
  }

  /**
   * Resolves true when the pane finishes mounting, including with a recovery
   * offer in place of a session. Resolves false when mount fails or is aborted.
   * Never rejects.
   * The initial-tab health signal reads this for the local terminal.
   */
  get ready(): Promise<boolean> {
    return this._readyPromise
  }

  /** Whether the accepted backend screen frame says the program is tracking
   *  the pointer (a DECSET 1000/1002/1003 program). One reading of one frame
   *  field, for every gesture that asks — the pointer intents the program is
   *  sent, the live selection's own stance, and the pane's right-click
   *  (nocx-a9x6u). "Never" while no frame has been accepted: a pane with no
   *  program is a pane whose right-clicks nobody else owns. */
  private get mouseReporting(): boolean {
    return this._cellModel?.current()?.state.mouseTracking ?? false
  }

  /** Whether the pane walked into a child domain that names a remote host
   *  — the one state in which this tab cannot speak for the machine in
   *  front of it (nocx-695k.3, regressed by 6cba76fd). The session's own
   *  domain is the stack's ROOT (seeded from the lane tier at
   *  establishment, ADR-0024 §6); a child above it is a place we entered
   *  by hand, and remote discovery needs a MANAGED connection we own — a
   *  hand-typed `ssh` is a child process of the shell. A child that names
   *  no host (a local child — docker exec, su) is still on the machine
   *  the root speaks for, so only a child naming a remote host voids the
   *  scope. Reads the kernel's domain stack, not the projection view:
   *  the view carries host/user but no root-vs-child identity, and the
   *  root position is the only fact that distinguishes "on the profile's
   *  own host" from "walked onto another one" without comparing host
   *  strings. */
  private get _paneWalkedToRemoteChild(): boolean {
    return this.lifecycle.domainStack.length > 1 && this._host !== ''
  }

  /** The ports.* target this tab's session scopes to (nocx-wzc4.8): the
   *  reserved "local" for a local shell, the saved-profile id for a
   *  saved-profile SSH tab, null for an alias tab — an alias has no
   *  profile until it is adopted, so it has no valid ports scope. Null
   *  also while the pane walks on a remote host it reached by hand — the
   *  scope follows where the pane IS, never how it was opened. */
  /**
   * HOW THIS PANE WAS OPENED, for a caller that must open another one the same
   * way — the tab menu's Duplicate (nocx-ouru5.1.4). Null for a local pane.
   *
   * THE CHROME IS THE ONLY THING THAT KNOWS IT: the chain stores where a pane
   * APPLIES (`user@host:port`), never which saved connection it was opened
   * from, and a saved connection carries the port and the credentials. A copy
   * that resolved the endpoint instead would dial the same host on its default
   * ssh port with no profile behind it, which is a different service and not a
   * copy of this tab.
   *
   * Read-only and unparsed: the caller hands it straight back to buildSSHPane,
   * which is the one place that decides what an ssh pane is opened with.
   */
  sshOptions(): {
    profileId: string
    host: string
    user?: string
    port?: number
    name?: string
  } | null {
    if (!this.sshOpts) return null
    const route = { ...this.sshOpts }
    delete route.restore
    return route
  }

  get portsTargetId(): string | null {
    if (this._paneWalkedToRemoteChild) return null
    return this.backendPaneId
  }

  /** The saved connection this tab was opened from, or null. Quick Connect and
   *  a hand-typed host carry `''` — no profile — and the surfaces that must
   *  tell "saved" from "ad-hoc" (the pane head, the Git panel) read THIS one
   *  answer through helper-axis.ts's fold rather than testing the raw option. */
  savedProfileId(): string | null {
    return savedProfileId(this.sshOpts?.profileId)
  }

  /** Why portsTargetId is null, when it is null because the pane went
   *  somewhere we cannot enumerate: the user@host of the remote child the
   *  pane walked into — the same derivation the location line shows, so
   *  the panel names the host exactly as the block header does. '' when
   *  there is no such reason. */
  get portsUnavailableReason(): string {
    if (this._paneWalkedToRemoteChild) return this.locationLine()
    return ''
  }
  /** The BACKEND's pane id — the key `pane.connection` and
   *  `connection.helperRefresh` are addressed by — distinct from the tab's
   *  numeric id. The composition root compares it before forwarding a
   *  surface's press to this pane's connection (ALX-1019). */
  get backendPaneId(): string {
    return this.pane.paneId
  }

  panelLifetime(): AbortSignal {
    return this._bind.panels.signal
  }

  private _syncRemoteBridgeSession(): void {
    this._setRemoteBridgeSessionId(this.remoteBridgeTarget()?.sessionId ?? null)
  }

  private remoteBridgeTarget(): { sessionId: string; epoch: number } | null {
    const observation = this._connectionStore.current()?.observation
    const sessionId = this.session?.sessionId
    if (
      this._sessionExited ||
      sessionId === undefined ||
      observation?.remoteBridge !== true ||
      observation.sessionId !== sessionId
    )
      return null
    return { sessionId, epoch: observation.connectionEpoch }
  }

  async reconnectRemoteBridge(sessionId: string): Promise<void> {
    const target = this.remoteBridgeTarget()
    if (target?.sessionId !== sessionId) throw new Error('The remote helper session has changed')
    await this._connectionClient.reconnectPane(this.pane.paneId, target.epoch, 'soft')
  }

  /** The local directory sent for persistence, available before its write settles. */
  get lastVerifiedLocalCwd(): string | null {
    return this._reportedCwd || null
  }

  /** The machine this tab's content speaks for (B.9) — the session it was
   *  opened with, answered only while that session is live and in front.
   *  Null when there is no honest answer: no session yet, or a session
   *  that has exited. Inside a nested environment the origin answers with
   *  the ACTIVE domain's view instead — blank (cwd and host null) for a
   *  child that has not reported, never the local session's values, which
   *  would show one machine's files while the user acts on another's
   *  (§0, the same rule the ports target applies).
   *  `kind` is how the session was opened, never inferred from the cwd or
   *  the title. `cwd`, `cwdVerified` and `host` are the ACTIVE domain's
   *  view (lifecycle/domain-environment.ts) — they follow the domain the
   *  lane's published fact names as active, blank over a lane gap, and the
   *  host never claims a remote target a fact did not name (bead
   *  nocx-u7uh.11). `cwd` is the verified-flag pair from _cwd /
   *  _cwdVerified: the composition layer may hand a VERIFIED cwd to
   *  files.open as rootPath (D2) and must surface an unverified one (AD-5). */
  activeOrigin(): Omit<ActiveOrigin, 'paneId'> | null {
    if (this.session === null || this._sessionExited) return null
    const observation = this._connectionStore.current()?.observation ?? null
    const remote = this.sshOpts !== undefined || this._typedSSH !== null
    return {
      sessionId: this.session.sessionId,
      kind: remote ? 'ssh' : 'local',
      // The axis rides the origin only for a pane that HAS a connection: a
      // local tab has none, and an SSH tab speaks for its connection only
      // after the backend has described it (ADR-ba6xet1b). The member is
      // copied verbatim; this layer decides nothing about it.
      connection:
        remote && observation !== null
          ? {
              paneId: observation.paneId,
              connectionId: observation.connectionId,
              helper: observation.helper,
            }
          : null,
      // '' is "no cwd yet" inside the live session (a session opened with
      // no cwd, a fresh domain that has not reported yet, or a lane gap).
      cwd: this._cwd === '' ? null : this._cwd,
      cwdVerified: this._cwdVerified,
      cwdFollow: true,
      host: this._host || null,
      // NAMED, never bare: this is the string a person is shown when the
      // tab is not in front of them (the operations list), and it says
      // "This machine" for a local session rather than nothing at all.
      machine: machineName(this._user, this._host),
    }
  }

  /** The helper axis's ONE press, wherever it is made from.
   *
   *  The epoch is the observation's own, read from the pane's
   *  ConnectionStore at the moment of the press — the store owns it, and the
   *  origin snapshot no longer carries a copy (ALX-1019). The head and the
   *  Git panel both come through here; a press the backend refuses is a
   *  stale press (a newer observation already replaced the button the
   *  person saw), so it is logged and never turned into a dialog. */
  pressHelperRefresh(): void {
    const observation = this._connectionStore.current()?.observation
    const axis = helperAxis(observation?.helper ?? null)
    if (observation === null || observation === undefined || axis?.action !== 'refresh') return
    void this._connectionClient
      .refreshHelper(observation.paneId, observation.connectionEpoch)
      .catch((err: unknown) => {
        log.warn('nocx: the helper refresh press was not accepted', {
          pane: this.pane.paneId,
          error: err instanceof Error ? err.message : String(err),
        })
      })
  }

  /** This tab's session and the session that opened it, as the backend
   *  ADMITTED the edge at open (nocx-9hu9d). Answered while the tab holds a
   *  session — including one whose shell has exited, because that tab is
   *  still open and a person closing its parent is still owed the truth
   *  about what is on their screen.
   *
   *  Deliberately NOT answered through activeOrigin: that one asks which
   *  MACHINE the tab speaks for and goes silent inside a hand-typed `ssh`,
   *  which would hide exactly the tabs a close prompt most needs to name.
   *  PROVENANCE ONLY (ADR-0020 §5) — see lineage.ts. */
  /**
   * Ask the backend for this target's shared command-name set and hand it to
   * the tab's store.
   *
   * A failure is not silence. The store's five states are the surface's
   * whole vocabulary for this — `running`, `ready`, `stale`, `timed-out`,
   * `failed` — and a request that never answers must land on one of them, or
   * the dropdown goes back to telling every user that names are still
   * loading, which is true for exactly one of the five.
   */
  private async fetchCommandNames(sessionId: string, store: CommandSnapshotStore): Promise<void> {
    try {
      const res = await this.client.call<ShellCommandNames>('shell.commandNames', { sessionId })
      store.applySharedNames(res)
    } catch (err) {
      store.applySharedNames({
        state: 'failed',
        names: [],
        ageMs: 0,
        reason: err instanceof Error ? err.message : String(err),
        truncated: false,
      })
    }
  }

  lineage(): { sessionId: string; parentSessionId: string | null } | null {
    if (this.session === null) return null
    return {
      sessionId: this.session.sessionId,
      parentSessionId: this.session.parent?.sessionId ?? null,
    }
  }

  /** What is LIVE in this pane right now, for the prompts that name what a
   *  close would destroy (nocx-isoph.6, design D6): the command running in
   *  the foreground, and the machine the ACTIVE domain is talking to — so a
   *  hand-typed `ssh` names the machine the person is actually on, which is
   *  the whole reason this does not route through activeOrigin.
   *
   *  Null once the shell has exited, unlike `lineage`: that tab is still on
   *  screen and its provenance is still true, but nothing in it is running,
   *  and a close prompt that named it would be describing a loss that has
   *  already happened.
   *
   *  A running command whose program cleared its own title is still named
   *  here, which is where this parts company with `runningCommandTitle`: a
   *  cleared title is a statement about what to CALL the pane, and a person
   *  being asked whether to kill the work is owed the command either way. */
  liveWork(): { command: string | null; host: string | null } | null {
    if (this.session === null || this._sessionExited) return null
    const running = this.latestRunningRecord()
    const command = running === null ? null : running.command.trim()
    return { command: command === '' ? null : command, host: this.hostLabel() || null }
  }

  /**
   * When the foreground command started, in epoch milliseconds, or null when
   * nothing is running (nocx-edhcu).
   *
   * The ledger already stamps this — `CommandRecord.startedAt`, a WALL clock
   * precisely so it can be rendered as an age across a restart — so nothing
   * new is being remembered here. It is exposed for the overview's cards,
   * which say how long a thing has been going: "running" without a duration
   * is the fact a person already has from the spinner.
   */
  runningSince(): number | null {
    return this.latestRunningRecord()?.startedAt ?? null
  }

  /**
   * THE PANE'S LAST BLOCK — the command it last ran, finished or still
   * running, or null when it has run none.
   *
   * The ledger already holds this; nothing is remembered here. It is the
   * fact the overview's card wants, because "what did this pane last do" is
   * answered by a command and its outcome, not by whichever line happened to
   * be at the bottom of the buffer. Reading `top`'s process table one row at
   * a time told a person nothing at all.
   *
   * A record whose MARKER has gone (`disposed`) still counts. That flag says
   * the live marker was dropped — which happens when the block is
   * frozen — and not that the command never ran: filtering on it hid every
   * finished command, so a pane that had just run `ls` quoted nothing at all
   * while a pane still running one quoted it.
   */
  lastBlock(): PaneBlock | null {
    const records = this.ledger?.records() ?? []
    for (let i = records.length - 1; i >= 0; i--) {
      const rec = records[i]
      const command = rec.command.trim()
      if (command === '') continue
      return { command, status: rec.status, exitCode: rec.exitCode }
    }
    return null
  }

  /**
   * Is a program drawing on the ALTERNATE buffer — owning the whole screen?
   *
   * There are no blocks in that state and there is no last line worth
   * quoting either: a full-screen program repaints its own frame, so the
   * bottom row of the buffer is a fragment of a picture rather than a thing
   * the pane said. The card names the program instead.
   */
  fullScreen(): boolean {
    return this._bufferType === 'alternate'
  }

  /**
   * A FEW LINES OF WHAT THE PANE IS SHOWING, so a person can tell at a glance
   * what is going on in it (the overview's cards).
   *
   * WHICH lines depends on who is drawing. A full-screen program is read from
   * the TOP: `top` puts uptime, load and its task and memory summary in the
   * first rows and its process table below, `vim` names the file there, and a
   * pager its position — the head of the frame is the part that says what the
   * program is doing. Everything else is read from the BOTTOM, because a
   * shell's newest output is its last: what happened most recently is what a
   * person is asking about.
   *
   * Blank lines are dropped rather than reproduced. They carry no information
   * at this size and a card that spends two of its three lines on emptiness
   * looks broken.
   *
   * Read from the currently accepted backend frame, which is the only source
   * of active-grid rows and cursor position.
   */
  excerpt(limit = 3): string[] {
    const snapshot = this._cellModel?.current()
    if (!snapshot || limit <= 0) return []
    const lines: string[] = []
    const fromTop = this._bufferType === 'alternate'
    const start = fromTop ? 0 : Math.min(snapshot.cursor.y, snapshot.rows.length - 1)
    const end = fromTop ? snapshot.rows.length : -1
    const step = fromTop ? 1 : -1
    for (let row = start; row !== end && lines.length < limit; row += step) {
      const text = snapshotRowText(snapshot, row)
      if (text) lines.push(text)
    }
    return fromTop ? lines : lines.reverse()
  }

  /** The last non-blank row at or above the cursor in the accepted backend
   * frame. A trailing newline leaves the cursor on a blank row; skip it and
   * return the last row containing declared text. */
  lastOutputLine(): string | null {
    const snapshot = this._cellModel?.current()
    if (!snapshot) return null
    for (let row = Math.min(snapshot.cursor.y, snapshot.rows.length - 1); row >= 0; row--) {
      const text = snapshotRowText(snapshot, row)
      if (text) return text
    }
    return null
  }

  /** The active pane's raw env-view facts for the snippet provider (design
   *  §7.4): cwd, host and user of the ACTIVE domain, with the view's ''
   *  unknown-marker left intact — session-facts.ts maps that marker to
   *  null at its own boundary, the last one before a substitution. Null
   *  when no session owns the pane. Read at FIRE time: the provider is
   *  handed the pane, never a captured snapshot (bead nocx-jj77). */
  snippetEnv(): { cwd: string; host: string; user: string } | null {
    if (this.session === null || this._sessionExited) return null
    return { cwd: this._cwd, host: this._host, user: this._user }
  }
  /** Push the composed title to the host: program title, else the name
   *  of the running command, else the cwd label. */
  private pushTitle(): void {
    if (!this.host) return
    const commandTitle = this.runningCommandTitle()
    const title = this.programTitle || commandTitle || this.connectionTitle() || this.cwdTitle
    this.host.setTitle(title)
    // The location line earns a row only when the title is a name of its
    // own. With no program title the title IS the location, and a second
    // line would print the first one again. A running-command title is a
    // name of its own too — the command runs in a place, so the location
    // line is the missing half, not a duplicate — and the strip shows it
    // the same way it shows a program title.
    this.hooks.onSubtitleChange?.(this.programTitle || commandTitle ? this.locationLine() : '')
    // Agent-state classification keys on the program's own title, never
    // on the composed one: tabs.ts feeds this into detectAgentStatus.
    this.hooks.onProgramTitleChange?.(this.programTitle)
  }

  /** What this tab calls itself when no program and no command has named it:
   *  the saved connection's name beside its host, or the host alone for a
   *  connection nobody named (nocx-ouru5.1.2). '' for a local pane, whose
   *  title stays its directory.
   *
   *  The NAME is dropped once the pane has walked into a remote child: it is
   *  the connection the pane was opened from, and that is not where the
   *  command being typed will run — the same rule the ports scope and the
   *  composer's place line keep. */
  private connectionTitle(): string {
    if (this._typedSSH !== null) return `ssh ${this._typedSSH.host}`
    if (!this.sshOpts) return ''
    const host = this._host || this.sshOpts.host
    if (this._paneWalkedToRemoteChild) return host
    return connectionLabel(this.sshOpts.name, host)
  }

  /** The name of the currently running command, or '' when none: the
   *  latest ledger record still in flight — unless its program cleared
   *  its own title, in which case the cleared name stays gone. */
  private runningCommandTitle(): string {
    const rec = this.latestRunningRecord()
    if (rec === null || rec.id === this._clearedCommandId) return ''
    return rec.command.trim()
  }

  /** The most recent ledger record still running, or null when none. */
  private latestRunningRecord(): CommandRecord | null {
    const records = this.ledger?.records()
    if (!records || records.length === 0) return null
    for (let i = records.length - 1; i >= 0; i--) {
      if (records[i].status === 'running') return records[i]
    }
    return null
  }

  /** Where this tab is, following the ACTIVE domain (bead nocx-u7uh.11):
   *  `user@host` when the active domain has a host — the session-open ssh
   *  binding, or an ssh child domain's own published destination
   *  (nocx-ax79) — else the active domain's working directory. The pre-severance
   *  destination-from-the-submitted-line behaviour (owner, 2026-08-04,
   *  three times) is deliberately NOT re-added here: a parsed command line
   *  never populates an authenticated domain's identity, and a nested
   *  environment is a place with no directory until it tells us otherwise
   *  (nocx-695k.2). */
  private locationLine(): string {
    return this.hostLabel() || this._cwd
  }

  /** The ACTIVE domain's machine as a person names it — `user@host`, or the
   *  bare host when no user is known, and '' for a local shell. Extracted
   *  from `locationLine` rather than copied into `liveWork`: which machine we
   *  are on has one derivation, and a second one would agree everywhere
   *  anyone looked and disagree in the nested case both of these exist for.
   *
   *  The derivation itself now lives in `machine-name.ts`, because a second
   *  surface needed the same answer: the operations list names a machine per
   *  row and cannot ask a tab for it. What stays here is the ACTIVE domain's
   *  answer and the EMPTY one — `locationLine` falls back to the directory,
   *  which "This machine" would displace.
   *
   *  Public since nocx-njn8s, for the third caller: the approval prompt has
   *  to name the machine a proposed command would land on, and a hand-typed
   *  ssh is exactly the case where the session's own binding is the wrong
   *  answer. It reads this through PaneManager.sessionWhere rather than
   *  deriving anything of its own — same reason as the two above. */
  hostLabel(): string {
    return remoteMachineName(this._user, this._host)
  }

  /** Copy the environment projection's current view into the fields every
   *  derivation reads (`_cwd`, `_cwdVerified`, `_host`, `_user`,
   *  `programTitle` — the completion scope, the origin answer, the ledger
   *  records and the title all read these), then push every surface that
   *  presents them. Called by the projection on every environment change:
   *  an active-domain switch, an OSC 7 cwd, an OSC 0/2 title. */
  private _applyEnvironmentView(): void {
    const view = this.env?.view()
    if (!view) return
    // The ports scope is derived from the ACTIVE domain's host and the
    // kernel's stack, so the answer must be captured BEFORE the view copy
    // (which moves the pane's values into `_host`/`_user`) and compared
    // afterwards — entering or leaving a remote child flips it without a
    // tab switch, and the panel must re-scope then and only then.
    const portsTargetBefore = this.portsTargetId
    const portsReasonBefore = this.portsUnavailableReason
    this._cwd = view.cwd
    this._cwdVerified = view.cwdVerified
    this._isLocal = view.isLocal
    this._host = view.host
    this._user = view.user
    // THE TAB'S MARK FOLLOWS THE PANE ONTO A HOST IT WALKED TO BY HAND
    // (nocx-1el2h). `_host` is the only fact that says where the pane IS, so
    // entering or leaving a remote child re-publishes it — a local tab that
    // ran `ssh` inside a subshell is on another machine just as much as one
    // opened from a profile, and the strip said otherwise.
    this._publishRemote()
    this.programTitle = view.programTitle
    this.cwdTitle = directoryLabel(view.cwd, this.currentHome())
    this.editor?.setCwd(view.cwd)
    this.onTooltipChange(
      view.host
        ? `SSH ${view.user ? view.user + '@' : ''}${view.host}`
        : cwdTooltip(view.cwd, view.cwdVerified),
    )
    // The block header's `user@host`. Empty for a local shell, where the
    // machine is implied and printing it on every block would be noise;
    // present for an ssh child, which is exactly the case where it is not
    // implied — home/pi on a far host reads like /home/pi here. ONE
    // derivation, routed to both chips — the block header's frozen record
    // and the prompt's live destination must never disagree.
    const location = this._host ? this.locationLine() : ''
    this.scrollback?.blockManager.setLocation(location)
    // The composer hears the connection's NAME too (nocx-ouru5.1.2): its
    // place line answers "where does Enter go" with the saved connection first
    // and the host beside it. Dropped inside a remote child, where the pane is
    // somewhere the saved connection does not name (connectionTitle says why) —
    // and dropped when the name IS the machine it names, because the composer
    // draws those as two separate parts of one line, and `macmini · [server]
    // macmini` is one fact drawn twice (nocx-ygfkq). Both spellings a person
    // can type into the name field are compared: the host and the `user@host`
    // the line beside it shows.
    this.editor?.setLocation(
      location,
      this._paneWalkedToRemoteChild || nameRepeatsHost(this.sshOpts?.name, view.host, location)
        ? ''
        : (this.sshOpts?.name ?? ''),
    )
    this.pushTitle()
    // The origin answer changed (cwd, host, or the active domain itself):
    // origin-following surfaces (the Files panel's reveal) follow it live,
    // not on the next tab switch.
    this.hooks.onActiveOriginChange?.()
    // Where a restore will reopen this pane. Verified and local only — see
    // the hook's own comment for why a far host's path must not be stored.
    if (
      view.cwdVerified &&
      view.isLocal &&
      view.host === '' &&
      view.cwd !== '' &&
      view.cwd !== this._reportedCwd
    ) {
      this._reportedCwd = view.cwd
      this.hooks.onPaneCwdChange?.(view.cwd)
    }
    // The ports scope follows the pane (nocx-695k.3): entering or leaving
    // a remote child changes the target or the unavailable reason without
    // a tab switch, and the panel must re-scope immediately. Fired on
    // CHANGE only — a cwd-only view change on the same child (an OSC 7)
    // must not spin the panel's poll.
    if (
      this.portsTargetId !== portsTargetBefore ||
      this.portsUnavailableReason !== portsReasonBefore
    ) {
      this.hooks.onPortsTargetChange?.()
    }
    this._syncWhereSources(view.cwd, view.cwdVerified, view.isLocal)
    this._syncPaneContext()
  }

  /** This session's home, read fresh rather than mirrored (nocx-9bpeq.16):
   *  a mirror can only be kept in step by remembering to update it
   *  everywhere the session might change, and the source itself is the
   *  one place that already knows both the session id and the answer. */
  private currentHome(): string | undefined {
    const sessionId = this.session?.sessionId
    return sessionId ? this.hooks.sessionHome?.home(sessionId) : undefined
  }

  /**
   * Ask the pane's where-sources for a fresh answer exactly when the spec
   * says to (nocx-9bpeq.16, spec §3), and only then:
   *
   * - The session's home is opened (`ensure`) and subscribed to ONCE, the
   *   first time this pane sees a VERIFIED cwd for the session — never on
   *   the session-open cwd, which is a guess the provider would have to
   *   answer with its own default root. `_homeWiredSession` guards the
   *   once: every later call with the same session is a no-op here (the
   *   subscription is already live and will hear the rest).
   * - The branch source is asked again whenever the verified-cwd triple
   *   actually changes (`_branchRequestKey`), so a program-title update or
   *   a cwd replay does not reset its debounce for nothing. A settled
   *   block asks again unconditionally — see `_requestBranchAfterSettle`,
   *   called from `_onBlockFrozen` — because a `git checkout` moves the
   *   branch without moving the cwd, which this key would otherwise miss.
   *
   * Neither call happens at all for a session with no verified cwd: this
   * method is the one place that decides whether to ask, so a fake source
   * in a test sees exactly zero calls rather than a call it must itself
   * recognise as a no-op.
   *
   * `isLocal` is the environment projection's `view.isLocal` — "which
   * machine will the NEXT command actually run on" — never
   * `this.sshOpts === undefined` (tried in round 2 and reverted in round
   * 3): after a hand-typed `ssh host` inside a local tab, the verified cwd
   * this method receives is a path on the FAR host, and `this.sshOpts`
   * stays `undefined` for the life of the tab (it names how the SESSION
   * was opened, never what the shell inside it is doing). Gating on it
   * would ask `git.open` to resolve a remote path against the LOCAL
   * filesystem — showing the branch of whatever local directory happens
   * to share that path, or nothing, under a prompt that reads as remote.
   * `view.isLocal` is exactly the fact this decision needs, because it is
   * scoped to the ACTIVE DOMAIN rather than to the session. */
  private _syncWhereSources(cwd: string, cwdVerified: boolean, isLocal: boolean): void {
    const sessionId = this.session?.sessionId
    if (sessionId && cwdVerified) {
      const homeSrc = this.hooks.sessionHome
      if (homeSrc) {
        if (this._homeWiredSession !== sessionId) {
          this._homeWiredSession = sessionId
          this._homeUnsub?.()
          this._homeUnsub = homeSrc.subscribe(sessionId, (home) => this._onHomeKnown(home))
          // subscribe() does not replay a value already known (its own
          // contract) — a link click, or another pane on the same session,
          // may have resolved it before this pane ever asked.
          const known = homeSrc.home(sessionId)
          if (known !== undefined) this._onHomeKnown(known)
        }
        // The OPEN is a BACKGROUND call (main.tsx binds it with that
        // origin): it exists so a `~` can be drawn, and nobody pressed
        // anything for it. So a refusal must not be remembered as done —
        // the next verified cwd asks again, which is the same rule every
        // other background ask follows (ADR-8eej3e66 stage 1).
        this._ensureHome()
      }
    }
    if (this.branchSource) {
      // The sessionId guard (added in round 2) stays even though home's
      // gate above lacks one: an unset session would otherwise send
      // git.open an empty sessionId, which the backend refuses outright
      // rather than answering a result state — a guaranteed-wasted round
      // trip this gate can skip for free.
      const usable = Boolean(sessionId) && cwdVerified && isLocal && cwd !== ''
      const key = usable ? `${sessionId}|${cwd}` : ''
      if (usable && key !== this._branchRequestKey) {
        this._branchRequestKey = key
        const req: BranchRequest = { sessionId: sessionId ?? '', cwd, cwdVerified, isLocal }
        this.branchSource.request(req)
      } else if (!usable) {
        this._branchRequestKey = ''
      }
    }
  }

  /** Ask the session's home source for the home once, on the pane's account.
   *
   *  THE ONE OWNER of that ask (m3): a verified cwd asks, and so does the
   *  helper axis BECOMING serving (see _publishAxisChange). On an SSH tab the
   *  first ask is spent while the helper is still starting — the source
   *  refuses it with no `files.open` at all, which is the rule design §5.10
   *  sets — so without the second trigger the prompt line would keep the
   *  absolute path until the shell happened to report a new directory under
   *  `~`. The person would see the full path in a host that is answering.
   *
   *  A refusal is not remembered: the source keeps no rejected promise, and
   *  this flag only stops a burst of views from stacking calls while one is
   *  still unanswered. Nothing is surfaced — the prompt line keeps the
   *  absolute path, which is what "home unknown" already renders. The tab
   *  rides along so a connection whose helper does not serve spends no
   *  `files.open` on a home nobody could be told about. */
  private _ensureHome(): void {
    const sessionId = this.session?.sessionId
    const homeSrc = this.hooks.sessionHome
    if (!sessionId || !homeSrc) return
    if (!this._cwdVerified || this._cwd === '') return
    if (homeSrc.home(sessionId) !== undefined) return
    if (this._homeEnsurePending === sessionId) return
    this._homeEnsurePending = sessionId
    const settled = (): void => {
      if (this._homeEnsurePending === sessionId) this._homeEnsurePending = null
    }
    void homeSrc.ensure(sessionId, this._cwd, true, this.activeOrigin()).then(settled, settled)
  }

  /** A settled command block asks the branch source again (spec §3: "and
   *  when a command block settles (a `git checkout` changes it)"),
   *  unconditionally — the cwd string does not change when a checkout
   *  moves the branch, so `_syncWhereSources`'s dedup key would otherwise
   *  swallow exactly the event this exists for. Called from
   *  `_onBlockFrozen`, which fires at the end of every visual freeze.
   *  `isLocal` reads `this._isLocal` for the same reason
   *  `_syncWhereSources` reads `view.isLocal` — see its comment: the
   *  ACTIVE DOMAIN's locality, never the session's own. */
  private _requestBranchAfterSettle(): void {
    if (!this.branchSource) return
    const sessionId = this.session?.sessionId
    if (!sessionId || !this._cwdVerified || !this._isLocal || this._cwd === '') return
    const req: BranchRequest = {
      sessionId,
      cwd: this._cwd,
      cwdVerified: true,
      isLocal: true,
    }
    this.branchSource.request(req)
  }

  /** The session's home became known, or changed (nocx-9bpeq.16, spec §3):
   *  the composer restates its prompt line, and so does every command
   *  block this pane already holds — its OWN recorded branch, read back
   *  from `_blockBranch`, never the pane's current one (a block's branch
   *  is history; only its path takes the new `~` form). Ask/tool/text
   *  blocks are not command records and are out of this loop's reach —
   *  `blockManager.blocks` names only what it can reach.
   *
   *  The tab title re-derives too (nocx-1ebrs.45): home is learned
   *  asynchronously, AFTER the first OSC 7 that already named the tab
   *  with the raw path — resolving it is exactly the moment `~` becomes
   *  the truthful spelling. */
  private _onHomeKnown(home: string): void {
    this.editor?.setWhereFacts({ home, branch: this.branchSource?.branch() })
    for (const rec of this.scrollback?.blockManager.blocks ?? []) {
      setBlockWhere(rec.el, { home, branch: this._blockBranch.get(rec.id) })
    }
    this.cwdTitle = directoryLabel(this._cwd, home)
    this.pushTitle()
    this._syncPaneContext()
  }

  /** The pane's branch changed (nocx-9bpeq.16, spec §3): only the composer
   *  hears about it. A block's prompt line is what the pane knew AT
   *  SUBMIT — history, never revised — so this must never touch
   *  `blockManager.blocks`; that is `_recordBlockWhere`'s moment alone. The
   *  pane context strip is chrome, not history, so it hears every change
   *  the same way the composer does (decision §1 item 3). */
  private _onBranchChanged(branch: string | undefined): void {
    this.editor?.setWhereFacts({ home: this.currentHome(), branch })
    this._syncPaneContext()
  }

  /** Keep identity facts current without allocating alternate-only chrome.
   * ADR-3kqrem7v replaces the mockup's separate fullscreen context strip with
   * the shared running header so both presentations fit the same pane. */
  private _syncPaneContext(): void {
    const el = this.paneContext
    if (!el) return
    // ADR-3kqrem7v: the common command header is the only running chrome.
    // A separate fullscreen-only context strip would change the pane area.
    el.hidden = true
    if (this.scrollback?.mode === 'fullscreen') {
      const target = this.inputOwner() === 'pty' ? this.programTitle || undefined : undefined
      const facts: PaneContextFacts = {
        kind: 'program',
        program: this.programTitle || this.cwdTitle,
        path: cwdLabel(this._cwd, this.currentHome()),
        keyboardTarget: target,
      }
      updatePaneContext(el, facts)
      return
    }
    const path = cwdLabel(this._cwd, this.currentHome())
    const facts: PaneContextFacts = this._host
      ? { kind: 'remote', host: this.hostLabel(), path }
      : { kind: 'local', path, branch: this.branchSource?.branch() }
    updatePaneContext(el, facts)
  }

  /** Give a just-opened command block the where-facts known right now, and
   *  remember the branch it recorded (spec §3: "a block records the
   *  branch known at submit and never updates it afterwards"). Called
   *  once per block, at the moment its running element exists — the
   *  shell-originated open (`openBlock`) and the app-owned submit both
   *  reach it through the same `BlockRecord` their `beginBlock` call
   *  already returns via `blockManager.runningBlock`. */
  private _recordBlockWhere(block: BlockRecord): void {
    const branch = this.branchSource?.branch()
    this._blockBranch.set(block.id, branch)
    setBlockWhere(block.el, { home: this.currentHome(), branch })
  }

  // ── The ssh environment boundary (nocx-mlm7 P9) — SEVERED ────────────
  // The environment activation machinery (_withProfileOverlay,
  // _buildPendingAttempt, _takePendingAttempt, the ssh attempt lifecycle,
  // _classifyD/_enterEnvironment/_handleLocalD/_popEnvironment, and the
  // passport observation report) rode the byte stream — expected passport →
  // tagged A → B → local D. ADR-0024 §1 cuts every one of those paths:
  // nothing stream-derived may activate, suspend or restore an environment.
  // The migration bead (nocx-u7uh.11) reconnected the projection to
  // authenticated domains: the domain-environment projection
  // (lifecycle/domain-environment.ts) scopes cwd, host, title and
  // completion to the ACTIVE domain, and the passport machinery is deleted.
  // environment-commands.ts stays as the label classifier for environments
  // nocx could not integrate — it never names an authenticated domain.

  // ── PaneContent ──────────────────────────────────────────────────────────

  /**
   * THE RACE THIS AWAIT CLOSES, and why the wait is on this side of it.
   *
   * A pane's ids are minted SYNCHRONOUSLY so the chrome can go up in the
   * same turn the key was pressed (LayoutStore.OpenedTab), while the row
   * itself is written by a round trip that is still in flight. `open`
   * refuses a paneId that names no pane (-32602, nocx-isoph.2) — and that
   * refusal is deliberate and stays, because "the pane you named does not
   * exist" and "you named no pane" are different facts and defaulting the
   * first would hide it. So naming the pane before its row lands would
   * refuse the session and leave a tab that never appears.
   *
   * The session therefore waits for its pane's row. The alternative — let
   * `open` default a pane it cannot resolve — would buy the same ordering by
   * deleting the only check that can report a renderer minting ids the
   * backend never agreed to.
   *
   * A pane with NO row is not an error and does not wait forever: registered
   * resolves false (no layout store, or a create the backend refused) and
   * the open goes out exactly as it did before this bead, unanchored.
   */
  private async openRequestedSession(signal: AbortSignal): Promise<SessionHandle> {
    const adopted = await this.adoptLiveSession()
    if (adopted !== null) return adopted
    // Only a fresh shell needs a starting directory; adoption kept the live one.
    const startCwd = this.pane.startCwd
    const ssh = this.sshOpts
    const anchor: OpenAnchor = {
      ...((await this.pane.registered)
        ? {
            paneId: this.pane.paneId,
            ...(this.pane.restore || ssh?.restore ? { restore: true } : {}),
          }
        : {}),
      ...(startCwd ? { cwd: startCwd } : {}),
    }
    // AD-1: the shell must start in the measured grid, before it can print.
    // Adopted sessions keep their accepted geometry until this pane fits them.
    if (this._latestViewport) {
      this.fitUsableViewport(this.usableViewport(this._latestViewport))
    }
    // WHAT THE PERSON SEES WHILE THIS TAKES MINUTES (nocx-q9od5). The open's
    // own stages end in 150 ms on a healthy link, but a first open of a host
    // where the helper is not installed is mostly a 15.3 MB upload — and the
    // pane said nothing at all for the whole of it. The card is mounted here,
    // where the call is made, and retired when it settles.
    this._beginOpeningStatement()
    try {
      if (ssh === undefined) {
        return await this.client.openSession(this._reportedSize(), anchor, this._watchOpeningCall)
      }
      const open = (attemptSignal?: AbortSignal) =>
        ssh.profileId
          ? this._connectionClient.openProfile(
              this._reportedSize(),
              ssh.profileId,
              anchor,
              this._watchOpeningCall,
              attemptSignal,
            )
          : this._connectionClient.openByHost(
              // Absence lets the alias's Port directive answer. An explicit
              // 22 is a choice that outranks it (nocx-u0yy1).
              this._reportedSize(),
              ssh.host,
              ssh.user,
              ssh.port,
              anchor,
              this._watchOpeningCall,
              attemptSignal,
            )
      try {
        return await open()
      } catch (err) {
        if (!anchor.restore || !isLocalNetworkUnreachable(err) || this._paneTarget === null) {
          throw err
        }
        this._endOpeningStatement()
        const target = this._paneTarget
        return await retryLocalNetworkOpen(
          err,
          signal,
          (attemptSignal) => {
            this._connectionStore.beginOpen()
            return open(attemptSignal)
          },
          (onCancel) => {
            this._waitingCardUp = true
            this._reconcileHeadCover()
            this._openingCard = mountOpeningCard(target, {
              title: t('opening.localNetwork', 'Waiting for macOS Local Network access'),
              host: this._openingDestination(),
              localNetworkHint: t(
                'opening.localNetworkHint',
                'If macOS asks for access, choose Allow. This tab will try again automatically.',
              ),
              onCancel,
            })
          },
        ).finally(() => {
          this._waitingCardUp = false
          this._reconcileHeadCover()
        })
      }
    } finally {
      this._endOpeningStatement()
    }
  }

  // ── The pane's own account of a slow open (nocx-q9od5) ──────────────────
  /** The card, once the open has outlived the grace below. */
  private _openingCard: OpeningCardHandle | null = null
  /** The pending open that the card's Cancel button withdraws. */
  private _openingCall: PendingCallView | null = null
  /** The grace before the card is drawn. An open that finishes sooner than
   *  this — every local pane, every repeat ssh open — shows no card rather
   *  than one that flickers; an open that lasts is what the card is for. */
  private static readonly OPENING_CARD_GRACE_MS = 300
  private _openingTimer: ReturnType<typeof setTimeout> | null = null
  /** The dispatcher's announce, handed to the client so the card can name its
   *  own call and cancel it. Bound once, in the constructor, so the identity
   *  the client keeps is stable. */
  private _watchOpeningCall = (call: PendingCallView): void => {
    this._openingCall = call
  }

  private _beginOpeningStatement(): void {
    this._endOpeningStatement()
    this._openingTimer = setTimeout(() => {
      this._openingTimer = null
      this._showOpeningCard()
    }, TerminalContent.OPENING_CARD_GRACE_MS)
  }

  private _openingState(): OpeningCardState {
    return {
      title: t('operations.waiting.open', 'Opening your terminal'),
      host: this._openingDestination(),
      onCancel: () => this._openingCall?.cancel(),
    }
  }

  /** The machine the card names. The environment projection has not run yet
   *  — nothing is bound — so the answer is the destination the person
   *  clicked, which is the one thing about this wait that is already true. */
  private _openingDestination(): string {
    const bound = this.hostLabel()
    if (bound !== '') return bound
    const ssh = this.sshOpts
    if (ssh === undefined) return ''
    return remoteMachineName(ssh.user, ssh.host)
  }

  private _showOpeningCard(): void {
    if (this._disposed || this._paneTarget === null) return
    if (this._openingCard !== null) return
    // A session that arrived is the end of the wait, whatever the call is
    // still doing: a card under a live shell would be a claim about nothing.
    if (this.session !== null) return
    this._openingCard = mountOpeningCard(this._paneTarget, this._openingState())
    // The call's card speaks for this wait now: the pane's own one stands
    // down rather than repeating it underneath (ALX-3211, nocx-q9od5).
    this._syncPaneWaiting()
  }

  private _endOpeningStatement(): void {
    if (this._openingTimer !== null) {
      clearTimeout(this._openingTimer)
      this._openingTimer = null
    }
    this._openingCard?.dispose()
    this._openingCard = null
    this._openingCall = null
    // The call's card is gone: whatever wait is still true about this pane —
    // a transport being re-established with no frame to draw — is the pane's
    // own to state now (ALX-3211).
    this._syncPaneWaiting()
  }

  private _showInventoryOffer(message: string): void {
    if (!this._paneTarget || this._disposed) return
    if (this._inventoryOffer) this._inventoryOffer.set(message)
    else {
      this._inventoryOffer = mountSessionInventoryOffer(this._paneTarget, message, () => {
        void this._retryInventoryAdoption()
      })
    }
    this.scheduleLiveResize()
  }

  /** Re-ask the unanswered inventory/claim, not the SSH connection owner.
   * Only a confirmed absence may take openSession's existing fresh-shell path. */
  private async _retryInventoryAdoption(): Promise<void> {
    if (!this._pendingAdoption || this._inventoryRetrying || this._disposed) return
    const signal = this.mountAbortController?.signal
    if (!signal || signal.aborted) return
    this._inventoryRetrying = true
    this._adoptAttempted = false
    this._inventoryOffer?.set(null)
    try {
      await this._bindSession(signal, 'recover')
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      log.warn('nocx: the recovery attempt for this pane failed', {
        pane: this.pane.paneId,
        error: message,
      })
      this._showInventoryOffer(
        t('app.restore.couldNotRestore', 'This tab’s session could not be restored ({error}).', {
          error: message,
        }),
      )
    } finally {
      this._inventoryRetrying = false
    }
  }

  /**
   * Take back the session the coordinator is already running for this pane,
   * answer null so a new one is opened, or refuse to answer (design D5, §5).
   *
   * THE ATTEMPT IS MADE AT MOST ONCE per bind, whatever happens to it. The
   * caller retries on a host-key refusal, and a second claim would be a
   * second attempt to take a session this pane has already established it
   * cannot have — the ssh fallback is what the retry is about.
   *
   * THE THREE ANSWERS ARE NOT TWO (nocx-3an1s.1.5). Null is the thunk's
   * proven absence, and a fresh shell is the right recovery. Anything else it
   * throws used to be read as absence too, and that is the defect: a claim
   * never got an answer, or a live list that could not be read, says
   * nothing about whether the shell ended. Those are rethrown as what they
   * are, and the caller keeps the pane instead of opening a second shell.
   */
  private async adoptLiveSession(): Promise<SessionHandle | null> {
    const adopt = this.hooks.adoptSession
    if (adopt === undefined || this._adoptAttempted) return null
    this._adoptAttempted = true
    try {
      return await adopt()
    } catch (err) {
      if (err instanceof LiveSessionUncertainError) throw err
      log.warn('nocx: the live session for this pane could not be taken back', {
        pane: this.pane.paneId,
        error: err instanceof Error ? err.message : String(err),
      })
      return null
    }
  }

  private async openSessionWithHostKeyRecovery(
    signal: AbortSignal,
    open: () => Promise<SessionHandle> = () => this.openRequestedSession(signal),
  ): Promise<SessionHandle> {
    for (;;) {
      try {
        return await open()
      } catch (err) {
        // The connect-time ask (ADR-0069) is checked FIRST: its shape is a
        // superset of the plain host-key failure — it carries the same
        // evidence, nested, when the key also needs a trust decision — so
        // checking host-key-only second is what keeps a combined refusal
        // from ever raising two dialogs in sequence.
        const ask = helperConsentAskFromOpenError(err)
        if (ask && this.hooks.onHelperConsentAsk) {
          const answer = await this.hooks.onHelperConsentAsk(ask, signal)
          if (!answer) {
            throw new Error(`The connection to ${ask.host} needs an answer before it can continue`)
          }
          if (signal.aborted) {
            throw new Error('SSH open cancelled')
          }
          // THE ANSWER IS THE HOST'S (ADR-727g63tr decision 1), recorded by
          // the fingerprint the ask named, so the retry carries no copy of it:
          // it reads the same record the first attempt would have. A record the
          // backend could not write is kept for this run and said out loud, in
          // the head, rather than lost silently or turned into a dialog the
          // person answers again on the next connect.
          this._connectionHead?.note(answer.note ?? null)
          continue
        }
        const evidence = hostKeyEvidenceFromOpenError(err)
        if (!evidence || !this.hooks.onHostKeyError) {
          throw err
        }
        const accepted = await this.hooks.onHostKeyError(evidence, signal)
        if (!accepted) {
          throw new Error(`Host key was not trusted for ${evidence.host}`)
        }
        if (signal.aborted) {
          throw new Error('SSH open cancelled')
        }
      }
    }
  }

  private _mountConnectionHead(target: HTMLElement, command?: string): void {
    this._connectionHead = mountConnectionHead(target, {
      store: this._connectionStore,
      ...(command === undefined ? {} : { command }),
      onReconnect: () => void this.reconnectFromHead(),
      onOpenPlain: (paneId, epoch) => void this.openPlainFromHead(paneId, epoch),
      // The axis action is the backend's offer; this layer only presses it
      // with the epoch the button was drawn from, and the redial is observed
      // on the next pane.connection. A refusal is a stale press — the newer
      // observation has already replaced the button the person saw — so it
      // is logged and never turned into a dialog.
      // The head decides WHICH action is offered; the press itself is the
      // pane's one method, which reads the live epoch from the store.
      onRefreshHelper: () => {
        this.pressHelperRefresh()
      },
      onHostSettings: () => {
        const profileId = this.sshOpts?.profileId ?? ''
        if (profileId !== '') this.hooks.onOpenHostSettings?.(profileId)
      },
      profileId: this.savedProfileId(),
    })
  }

  async mount(target: HTMLElement, host: PaneHost, signal: AbortSignal): Promise<void> {
    if (this._disposed) return
    this.host = host
    // The pane the degraded-session card overlays. Captured here because
    // the status can arrive at any point in the session's life, long after
    // mount returned.
    this._paneTarget = target
    // The corner mark, mounted with the pane and driven imperatively after.
    // Absent in the healthy state, so mounting it here costs an empty host
    // element and nothing else.
    this._connectionMark = mountConnectionMark(target)
    // THE HEAD IS PAINTED ON THE FIRST FRAME (Q1, review finding B): it is a
    // pane's own chrome, and waiting for the scrollback to be built put it
    // after the backend's first observation. It claims nothing until that
    // observation arrives; the placement below moves it above the transcript.
    if (this.sshOpts !== undefined) {
      this._mountConnectionHead(target)
    }
    this._publishRemote()

    // Wire the signal: if the tab is disposed during mount, abort.
    if (signal.aborted) {
      this._readyResolve(false)
      return
    }
    this.mountAbortController = new AbortController()
    const onAbort = () => this.mountAbortController?.abort(signal.reason ?? 'pane-closed')
    signal.addEventListener('abort', onAbort, { once: true })

    try {
      // Wait for pane to become visible and have proper dimensions.
      await new Promise((resolve) => requestAnimationFrame(resolve))

      if (signal.aborted) {
        this._readyResolve(false)
        return
      }

      const agentClient = new AgentClient(this.client.dispatcher)
      const agentRecords = new AgentRecordsClient(this.client.dispatcher)
      // ── DOM scrollback controller ───────────────────────────────────────
      this.scrollback = new ScrollbackController({
        pane: target,
        awaitingRemoteGrid: this.sshOpts !== undefined,
        liveContentHeight: () => this.liveContentHeight(),
        cellMetrics: () => this.liveCellMetrics(),
        now: () => performance.now(),
        snapshotStore: this.snapshotStore,
        // This per-tab store receives backend-authenticated command snapshots;
        // frozen headers and the editor must read the same instance.
        onClear: () => {
          this._lastFrozenBlock = null
          this._automaticFrameOwner = null
          this._pendingAutomaticAttachment = null
          this._screenHandbackRevision = -1
          this._screenHandbackSnapshot = null
          this._deferredPromptBoundary = null
          this._screenHandbackAwaitingBoundary = false
          this.clearGrants()
        },
        onBlockFrozen: (rec) => this._onBlockFrozen(rec),
        onBlocksRemoved: (elements) => {
          this.hooks.onStepSourceRemoved?.(elements)
          const gone = new Set(elements)
          for (const [entryId, indexed] of this._blockIndex) {
            // A restored turn owns its entire subtree, but only its root
            // appears in the removal list. Commands inside have their own ids.
            let owner: HTMLElement | null = indexed.element
            while (owner && !gone.has(owner)) owner = owner.parentElement
            if (!owner) continue
            this._blockIndex.delete(entryId)
            this._restoredRows.delete(entryId)
          }
        },
        paintStoredRows: (block, rows, reserve) => {
          const fit = this._cellFit
          const metric = fit !== null && fit.begin() ? metricOf(fit) : null
          paintStoredRows(block, rows, {
            metric,
            reserve,
            palette: fromITheme(getCurrentTheme()),
            // cell-fit's batch write (nocx-2v80t.3.18): warmed here, once
            // for the whole block, so `boxOf` inside `paintRow` above is a
            // pure cache read — `fit.warm` itself is a no-op when `begin`
            // found nowhere to measure.
            warm: fit ? (candidates) => fit.warm(candidates) : undefined,
          })
          // The frozen-line drift instrument (nocx-4n6sj, off by default):
          // only a FROZEN block's rows are worth measuring — a running
          // block's output is still arriving and remeasuring it on every
          // chunk would be noise, not a sample.
          if (!block.classList.contains('cmd-block-running')) {
            recordStoredBlock(block, rows.lines.length, blockColumnsOf(rows.lines))
          }
        },
        sessionName: (id) => this.hooks.sessionName?.(id) ?? null,
        // The copy path is handed a TURN's entry id (blocks.ts reaches it
        // only for a block whose kind is `ask`), and a turn's answer is its
        // `text` children joined — never an artifact of its own, which since
        // ADR-0040 it does not have (nocx-3dteo).
        answerText: (entryId) => answerTextForTurn(this.client, entryId),
        // What a tool call returned, read back from the action entry it was
        // recorded under — the handle agent.runToolCall sends instead of the
        // bytes (nocx-hp8p2.13).
        toolResult: (actionEntryId: string) => toolResultForEntry(this.client, actionEntryId),
        inspectStep: this.hooks.onInspectStep ? this._inspectAgentStep : undefined,
        runningActions: this.runningActions,
        // The live tier's surface follows the pane's hands (nocx-zg3k3.10.4):
        // it is the unstructured mode's alone, and a return to the live end
        // is what drops a stale past so the next scroll-up reads the head.
        onModeChanged: (mode) => {
          this._liveHistory?.setMode(mode === 'unstructured' ? 'unstructured' : 'other')
          // A scroller width that moved under a running program is fitted at
          // the prompt, where every other width decision is taken.
          if (
            (mode === 'idle' || mode === 'unstructured') &&
            this._scrollerRefitOwed &&
            !this._summoned
          ) {
            this._scrollerRefitOwed = false
            this.refitIfResized()
          }
        },
        onTailFollow: (following) => {
          if (following) this._liveHistory?.tailReengaged()
        },
      })
      this.scrollback.blockManager.setVisible(this._active)

      // ── THE LIVE REGION'S PAINTER (nocx-zg3k3.2.5) ─────────────────────
      // What a person SEES in the live region is the cell painter drawing
      // the model's revisions (the backend's frames). The surface is the
      // FIRST child of the grid wrapper the echo shift translates
      // (controller._applyEchoShift owns that transform), so the painted
      // rows move with the grid; the input element is appended after the
      // painter surface, so keyboard and pointer events use the same
      // committed cell model that supplies the visible rows.
      const painterSurface = document.createElement('div')
      painterSurface.classList.add('terminal-live-grid')
      const mountTarget = this.scrollback.mountTarget
      mountTarget.insertBefore(painterSurface, mountTarget.firstChild)
      this._painterSurface = painterSurface
      // THE measuring authority, shared with the frozen blocks: the probe
      // lives on the scrollback stack, where cell-metric publishes
      // --term-cell-width / --term-cell-delta, and takes its signature from
      // a .term-line — one owner of "does this cell land on the grid", per
      // the design's measurement seam. begin() runs per apply: mount, font
      // loads, zoom and dpr changes move the published numbers, and a
      // verdict must never outlive the numbers it was measured with.
      this._cellFit = createCellFit(
        () => this.scrollback?.scrollbackInner ?? null,
        undefined,
        // A face that lands after its first measurement changes the advance of
        // every glyph it now serves — yazi's private-use icons measured as the
        // primary font's .notdef and then swapped for a 1em glyph, moving the
        // columns after them (nocx-peg8e.1.3). cell-fit cannot repaint; this
        // pane can, through the same path a font-setting change takes.
        () => this._refreshFontMetrics(),
      )
      this._painter = createCellPainter({
        surface: painterSurface,
        metric: () => {
          const fit = this._cellFit
          if (fit === null || !fit.begin()) return null
          return metricOf(fit)
        },
        // The batch write before every paint (nocx-zg3k3.2.13), the same
        // fit the stored rows warm — so a cluster new to the session is
        // measured before it paints, not left at the default spacing.
        warm: (candidates) => this._cellFit?.warm(candidates),
        // The input element rides the caret the painter draws (nocx-zg3k3.3.1):
        // one owner of "where is the caret", two readers. Read lazily, because
        // the painter is built before the element is.
        onCaretPlaced: (at) => this._intentInput?.placeAt(at.left, at.top, at.height),
        palette: livePalette,
      })
      // A theme switch repaints the live grid in place (nocx-zg3k3.28); the
      // painter sees the new palette and repaints every row.
      this._themeUnsub = subscribeThemeChanges(() => {
        const current = this._cellModel?.current()
        if (current) this._paintFrame(current)
      })

      // Font identity changes can keep the same probe size. Both the explicit
      // choice and late metric changes invalidate ink through one batched path.
      const inner = this.scrollback.scrollbackInner
      this._fontUnsub = subscribeTerminalFontChanges(() => this._refreshFontMetrics())
      if (typeof ResizeObserver !== 'undefined') {
        measureNaturalAdvance(inner)
        const probe = inner.querySelector<HTMLElement>('.cell-metric-probe')
        if (probe) {
          this._fontMetricObserver = new ResizeObserver(() => this._refreshFontMetrics())
          this._fontMetricObserver.observe(probe)
        }
      }

      // ── THE LIVE TIER'S SCROLLBACK SURFACE (nocx-zg3k3.10.4) ───────────
      // The rows above the live rectangle when no shell integration has
      // ever produced a block: pages of the emulator's own scrollback,
      // painted by the same painter (paintRow, the primitive above) with
      // the same measuring authority (the fit at the painter's own metric
      // supplier) and the live painter's own palette. The session seam is
      // bound per session in attachSession; the mode and the tail follow
      // arrive through the controller's hooks, wired above.
      const liveHistory = new LiveHistorySurface({
        scroller: this.scrollback.scrollbackArea,
        stack: this.scrollback.scrollbackInner,
        columns: () => this._cellModel?.current()?.geometry.cols ?? null,
        metric: () => {
          const fit = this._cellFit
          if (fit === null || !fit.begin()) return null
          return metricOf(fit)
        },
        warm: (candidates) => this._cellFit?.warm(candidates),
        palette: livePalette,
      })
      this._liveHistory = liveHistory

      // THE GRID'S WIDTH IS THE SCROLLER'S, AND THE SCROLLER CAN CHANGE IT
      // ALONE (nocx-zg3k3.30). usableViewport reads `.scrollback-area`'s
      // clientWidth, which a classic scrollbar narrows — and WebKitGTK shows
      // one for a moment while a layout overflows the scroller, gutter rule
      // or not (measured in the e2e container: 974 against 984, scrollHeight
      // 799..1238 over a 626 box). The pane's box does not move, so the pane's
      // observer delivers nothing when the bar goes, and a grid fitted with it
      // up stayed one column short. Watching the scroller itself refits on the
      // width it now has; height changes here are the transcript's, and the
      // width test keeps them out.
      //
      // Only at the prompt, or in a session with no prompt to wait for. A running program — a full-screen one frozen
      // under an Ask above all — is never resized by anything but the pane
      // (nocx-2v80t.3.50; ask-about-full-screen-program asserts no WINCH),
      // and the answers it is frozen under are exactly what overflows the
      // scroller. A move seen then is owed, and the next prompt fits it.
      if (typeof ResizeObserver !== 'undefined') {
        const area = this.scrollback.scrollbackArea
        let seenWidth = area.clientWidth
        this._scrollerWidthObserver = new ResizeObserver(() => {
          if (this._disposed || area.clientWidth === seenWidth) return
          seenWidth = area.clientWidth
          const mode = this.scrollback?.mode
          if ((mode !== 'idle' && mode !== 'unstructured') || this._summoned) {
            this._scrollerRefitOwed = true
            return
          }
          this.refitIfResized()
        })
        this._scrollerWidthObserver.observe(area)
      }

      // ── Pane context strip (decision 2026-09-15-terminal-screen-mockup-
      // decision.md §1 item 3) — chrome above the transcript, never a row
      // inside it. Inserted BEFORE scrollbackLayout rather than at
      // `target.firstChild`: the controller's own constructor already
      // claimed that slot (`opts.pane.insertBefore(this.scrollbackLayout,
      // opts.pane.firstChild)`), so this is the one ordering that puts the
      // strip ABOVE the layout without racing it.
      this.paneContext = createPaneContext({ kind: 'local', path: '~' })
      this.paneContext.hidden = true
      target.insertBefore(this.paneContext, this.scrollback.scrollbackLayout)

      // The head was mounted on the first frame; the scrollback claimed the
      // pane's first child since then, so put the strip back above it.
      if (this._connectionHead !== null) {
        target.insertBefore(this._connectionHead.element, this.paneContext)
      }
      this._publishConnectionState()

      if (signal.aborted) {
        this.scrollback.dispose()
        this.paneContext?.remove()
        this.paneContext = null
        this._readyResolve(false)
        return
      }

      // ── THE PANE'S INPUT ELEMENT (nocx-zg3k3.3.1) ───────────────────────
      // Appended after the painted grid, so it is the topmost input surface.
      // What a person SEES is the painter's cells; this element is invisible,
      // and it exists because an IME draws its candidate window against a
      // focused editable element's position — so it is placed where the caret
      // is (onCaretPlaced above), not at the page's fallback corner.
      const intentInput = new IntentInput({
        emit: (intent) => this.onSessionIntent(intent),
        onPartialWheel: (payload) => {
          if (this.session && this._connectionGate() === 'send')
            discardReversedWheelSteps(this._sessionCallQueue, this.session, payload)
        },
        // The pointer's cell is the painter's mapping, not a second geometry
        // calculation in the input element. A frame may arrive between event
        // delivery and handling, so read the currently installed mapping.
        surface: this.scrollback.scrollbackArea,
        cellAt: (clientX, clientY) => {
          const mapping = this._painter?.mapping()
          const rect = painterSurface.getBoundingClientRect()
          const cell = mapping?.pixelToCell(clientX - rect.left, clientY - rect.top)
          return cell === null || cell === undefined ? null : { x: cell.col, y: cell.row }
        },
        // Mouse reporting is an emulator mode. Use only the latest accepted
        // backend frame; with no accepted mode the pointer remains available
        // to selection and native scrollback.
        mouseTracking: () => this.mouseReporting,
        // The wheel is counted in LINES, so it needs the row pitch: the
        // painter's accepted cell height, which is the same number the caret,
        // the selection and hit-testing are placed by (nocx-1ebrs.26). A
        // second derivation here would be a second answer to "how tall is a
        // row", and the one the program was resized against is this one.
        lineHeight: () => this.liveCellMetrics()?.cellHeight ?? 0,
        // THE CHORD IS THE PANE'S, not the program's: consumed before it
        // becomes an intent, and handed to the ONE opener every keyboard
        // boundary answers through (design §10.1, AD-8) — the same
        // handler the editor arbiter calls.
        consume: (e) => {
          // ADR-3kqrem7v: an explicit focus gesture, never steal Tab from
          // the running program. Once a native header button has focus,
          // browser Tab/Enter/Space belong to that control instead.
          if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && e.key === 'F10') {
            const interrupt =
              this.scrollback?.blockManager.runningBlock?.el.querySelector<HTMLButtonElement>(
                '[data-block-control="interrupt"]',
              ) ??
              this.scrollback?.scrollbackInner.querySelector<HTMLButtonElement>(
                ':scope > .cmd-header [data-block-control="interrupt"]',
              )
            if (!interrupt || hasOpenOverlays()) return false
            interrupt.focus({ preventScroll: true })
            return true
          }
          if (!isSnippetChord(e)) return false
          this.handleSnippetChord()
          return true
        },
        // WHILE THE PROGRAM OWNS THE KEYBOARD, A KEY TYPED AT NOTHING IS THE
        // PROGRAM'S (nocx-1ebrs.66.1.19). The pane answers WHO may read an
        // unclaimed keyboard; the element answers what the key means, as it
        // does for every other key (AD-8).
        mayAdoptUnclaimedKey: (e) => this.adoptsUnclaimedKeys(e),
      })
      this.scrollback.mountTarget.append(intentInput.element)
      this._intentInput = intentInput

      // Grid dimensions and metrics arrive from accepted backend frames.

      // ── Command ledger (ADR-0008) ───────────────────────────────────────
      // Records open at the app-owned submit (ADR-0024 §5) and complete from
      // authenticated lifecycle events. The backend owns durable history and
      // sends the history.recorded receipt; the renderer only binds and paints
      // that result.
      this.ledger = new CommandLedger({ now: () => Date.now() })

      // ── Wire input ownership BEFORE opening the session ─────────────────
      // Completion (design §8.7–§8.9): the dropdown + ghost text surface,
      // composed here so the editor stays passive. Providers: command names
      // from the backend snapshot for this session (correct on a remote host,
      // it is the running shell's answer), history over the control
      // plane (environment-scoped, the directory rung), and local filesystem
      // paths — active only when this tab's session is a local shell, so a
      // local path can never masquerade as a remote one (§8.5).
      this.completion = new CompletionController({
        providers: createShellProviders({
          store: this.snapshotStore,
          queryHistory: (cwd, host, signal) =>
            queryHistory(this.client, 'directory', cwd, host, undefined, undefined, signal),
          completeFs: (text, cwd, signal) =>
            this.client.call<FsComplete>('fs.complete', { text, cwd }, signal),
          // The remote completion adapter (nocx-w7h.15): active only on
          // remote sessions, where it asks the remote shell's own
          // completion machinery — paths from the remote filesystem,
          // command names, and command-specific completions from bash
          // completion functions.
          completeShell: (params, signal) =>
            this.client.call<ShellComplete>('shell.complete', params, signal),
          sessionId: () => this.session?.sessionId ?? '',
          // The host provider is built inside createShellProviders (the
          // assembly it routes is plain code, not the DOM-bound quick-connect
          // module); this tab's ProfileClient is handed through, absent when
          // no connection manager is wired.
          profileClient: this.profileClient ?? undefined,
          // The snippet library (design §10.2) — rows beside command names
          // in the ONE dropdown, never a second suggestion surface.
          snippets: this.hooks.snippets,
        }),
        dropdown: new CompletionDropdown({
          onHover: (index) => this.completion?.select(index),
          onPick: (index) => this.completion?.acceptIndex(index),
          labels: completionDropdownLabels(),
        }),
        env: () => ({
          isLocal: !this.sshOpts && this._typedSSH === null,
          cwd: this._cwd,
          host: this._host,
        }),
        recallIsOpen: () => this.recall?.isOpen ?? false,
        // Accepting a snippet row resolves the body at THAT moment and
        // delivers it through the fire path; the dropdown never inserts the
        // row's own text, which is only the title (design §8, §10.2).
        acceptSnippet: (id) => this.hooks.onSnippetAccepted?.(id),
      })
      // The DOCUMENT-level layer, shared by both targets: the
      // vault-reference chip (a decoration, not a language), the quiet
      // composition-time candidate mark, and the unresolved-redaction field
      // a recalled masked row registers in. None of them is about shell
      // syntax, so a question keeps them; and they are built ONCE, so
      // switching targets reconfigures the editor with the same state
      // fields rather than minting fresh ones under the same document.
      const documentLayer = [
        secretChipExtension(),
        secretCandidateExtension(),
        unresolvedRedactionField,
      ]
      this.shellTarget = new ShellInputTarget(
        (intent) => this.sendIntent(intent),
        // The target carries the shell's editor extensions through the §8.8
        // seam: the shell highlighter and the completion surface — the two
        // that ARE about commands — on top of the shared document layer.
        [...shellExtensions(this.snapshotStore), ...this.completion.extensions(), ...documentLayer],
        // HOW THIS PANE FRAMES A SUBMIT (owner, 2026-11-10; nocx-evj4b.1.2):
        // asked per submit, because the answer is the pane's state at that
        // instant — a program can start, and a prompt can come back.
        () => this.submitPasteFraming(),
      )
      const vault = new VaultClient(this.client)
      this.vault = vault

      // The input-target registry (ADR-0004 §3): both targets registered,
      // shell active by default. The submit path below routes through
      // active().submit — the editor stays passive and never branches on
      // the mode. The agent target is constructed with this tab's seams:
      // the session id is read per submit (a reconnect mints a new
      // session — the target must never capture against a stale one).
      // The readiness store, built BEFORE the registry that reads it: one
      // owner for agent.status in this pane (AD-8, nocx-rikz5). What used
      // to be here was `() => new AgentClient(…).status()` handed to the
      // ask target — a function called at refusal time, which no surface
      // can render and nothing can repaint.
      const readiness = new AgentReadiness({
        // Match agent.ask's session; the backend resolves its durable pane pin.
        status: () => agentClient.status(this.session?.sessionId),
      })
      this.readiness = readiness
      this._readinessUnsub = readiness.subscribe(() => this.renderTargetChips())
      // And a write to the configuration behind that chip, whenever it lands
      // (nocx-1ebrs.66.1.28). The show seam below covers the writes this pane
      // cannot see; this covers the ones that are still in flight when it
      // arrives, which the show cannot.
      //
      // `afterPending` is the other half (ALX-2623): a status read issued
      // BEFORE the write is still in flight, and the dispatcher merges an
      // identical call into it — so a plain refresh would adopt the pair from
      // before the write and the chip would go on naming the old model. The
      // write's read waits that one out, the way a new chat already does.
      this._aiConfigUnsub = onAiConfigChanged(() =>
        this.refreshReadinessIfShown({ afterPending: true }),
      )

      this.inputTargets = createRegistry((target) => {
        // The per-target draft swap (nocx-4ff.7): snapshot the editor
        // under the OUTGOING target's id, restore the INCOMING target's
        // draft — text, selection (anchor/head) and scroll — so a round
        // trip returns exactly what was being edited and the other mode's
        // draft survives untouched. The editor stays passive: the host
        // drives the store, keyed by the registry's id; a third target
        // gets its own draft by registering.
        const prevId = this.activeTargetId
        if (this.editor && prevId !== null && prevId !== target.id) {
          const sel = this.editor.getSelection()
          // THE DRAFT SWAP MUST NOT EAT A SELECTION IT DOES NOT OWN
          // (nocx-a7mw7.7). replaceDoc and clear dispatch CodeMirror
          // transactions, and a transaction sets the DOCUMENT selection to
          // the editor's own — which silently discards a highlight the
          // person made in the scrollback. That is the highlight the flip
          // is FOR: Run → Ask over selected output is how the offer is
          // reached without dragging twice. Held across the swap and put
          // back, and only when it was never the editor's to begin with.
          const held = this.heldScrollbackRange()
          this.targetState.saveDraft(prevId, {
            text: this.editor.getDoc(),
            from: sel.from,
            to: sel.to,
            scrollTop: this.editor.getScrollTop(),
          })
          const draft = this.targetState.draft(target.id)
          if (draft) {
            this.editor.replaceDoc(draft.text, draft.from, draft.to)
            this.editor.setScrollTop(draft.scrollTop)
          } else {
            // No draft under the incoming id: the line is genuinely
            // cleared — the same seam a submit uses, so the vault
            // surfaces hold no stale findings from the other mode.
            this.editor.clear()
          }
          this.restoreScrollbackRange(held)
        }
        this.activeTargetId = target.id
        // THE TARGET THAT WAS SWITCHED TO MAY OWE THE PERSON A DRAFT
        // (nocx-evj4b.1.8, P2). A restored shell draft stored while Ask was
        // active is loaded by the swap above into a hidden editor. The rule
        // is the one predicate the ownership projection reads; this is its
        // other half — the target is on screen NOW, and the draft with it.
        if (this._restoredShellDraft() && this.editor !== null && !this.editor.isVisible) {
          this.editor.show({ focus: false })
        }
        // The line-start indicator renders the registry's active target
        // and nothing else repaints it: this notification IS its refresh
        // signal (ask-entry.ts). The indicator derives its own WORD from
        // the target id — the registry's label stays the registry's.
        this.indicator?.set(target.id, target.label)
        // Completion candidates belong to the target that produced them.
        // A selection can move focus away before the chord, so dismiss here
        // at the registry transition rather than relying on editor key order.
        if (prevId !== null && prevId !== target.id) this.completion?.dismiss()
        // And the editor wears the target's own layer: the shell's
        // highlighting and completion surface belong to the shell, so a
        // question typed at Ask is plain prose — never `Привет!` painted
        // as a command with an operator in it. One authority decides
        // both — the registry — and the editor stays passive.
        this.editor?.setTargetExtensions(target.editorExtensions?.() ?? [])
        // Entering Ask is the moment the person asks "what will answer
        // this?", so it is a moment to ask the backend rather than to
        // repaint a fact that may be minutes old. Leaving Ask only
        // repaints — a Run pane pays no readiness call.
        if (target.id === this.agentTarget?.id) this.refreshReadiness()
        this.renderTargetChips()
        this.reconcileGrantPresentation()
      })
      this.inputTargets.register(this.shellTarget)
      this.agentTarget = new AgentInputTarget({
        dispatcher: this.client.dispatcher,
        cancel: (runId) => agentClient.cancel(runId),
        steer: (runId, text) => agentClient.steer(runId, text),
        consumeGrants: () => this.clearGrants(),
        sessionId: () => this.session?.sessionId ?? '',
        cwd: () => this._cwd,
        // The ask's payload is the whole-block grants plus the renderer-owned
        // frozen frame when this editor was summoned over a running command.
        // The frame's block id is the same durable item id session.read accepts;
        // no rows or frame text cross the control plane.
        grants: () => {
          const automatic = this.automaticFrozenGrant()
          if (automatic === null) return this.grantedBlocks
          // A ROW MARK NARROWS THE ATTACHMENT, IT DOES NOT ADD ONE
          // (nocx-hp8p2.7). A selection inside the frozen screen is marked on
          // the attachment's own id plus a row span; sending the whole screen
          // beside it would be two items claiming one id, and the model would
          // read the screen it was asked to read a band of. The item stays
          // renderer-owned — which is what `automatic` says about an ITEM,
          // not about the mark — so the backend still answers it from the
          // pinned frame, now inside the span.
          const narrowing = this.grantedBlocks.find((grant) => grant.itemId === automatic.itemId)
          if (narrowing === undefined) return [...this.grantedBlocks, automatic]
          return this.grantedBlocks.map((grant) =>
            grant === narrowing ? { ...grant, automatic: true as const } : grant,
          )
        },
        onTurnAccepted: () => {
          this.assistantChatActive = true
          this.renderTargetChips()
          // The turn has taken the grants that existed when it was sent. A
          // pending automatic attachment belongs to that gesture, not to the
          // next question typed without pressing the chord again.
          this._pendingAutomaticAttachment = null
        },
        // A new answer block, kept at the bottom of the view — the same
        // rule a command's output lives by, which the ask path never had:
        // nothing scrolled when a block was ADDED, so a question landed
        // below the fold whenever the transcript already filled the pane
        // (and looked fine whenever it did not, which is why it read as
        // intermittent). The controller's scrollToBottom is a no-op while
        // the person has scrolled away to read, so this follows without
        openAnswer: (question, cwd, running?: RunningBlockActions) => {
          const handle = this.scrollback!.blockManager.addAnswerBlock(question, cwd, running)
          // THE TURN A KEY CAN REACH (nocx-hp8p2.14). A summoned answer is
          // remembered in _summonedAnswers and Escape stops it there; an
          // ORDINARY answer was remembered nowhere, so the only way to stop
          // one was the ⋮ menu and Escape read as a dead key. The action is
          // the exact object the menu got — one Stop, two ways to reach it.
          this._liveAnswer = running === undefined ? null : { el: handle.el, running }
          this.renderTargetChips()
          if ((this._summoned || this._summonHidden) && this._summonedCommand !== null) {
            // Keep every answer in ask order above the composer in the overlay
            // — or in the hidden stack while the chat is put away, which is the
            // same seat the person will reopen (ALX-3364).
            const surface = this._ensureSummonStack()
            if (surface !== null) {
              handle.el.classList.add('nocx-answer-overlay')
              surface.answers.appendChild(handle.el)
              this._summonedAnswers.push({ el: handle.el, terminal: false, running })
              // A deliberate follow-up moves the answer scroller to its new
              // current turn; subsequent content grows in that visible seat.
              if (!this._summonHidden) this._summonTail.toTail(surface.answers)
              this._renderSummonChip()
            }
          }
          this.scrollback?.scrollToBottom()
          // The streamed answer grows the block, and growth is the same
          // situation as arrival: stay at the bottom unless the reader has
          // gone elsewhere.
          return {
            ...handle,
            append: (text: string, blockId?: string) => {
              this._mutateSummonAnswers(() => handle.append(text, blockId))
              this.scrollback?.scrollToBottom()
            },
            // A tool call and a chunk of thinking grow the block exactly as
            // a delta does, so they follow for the same reason (nocx-shxv0,
            // nocx-s92so). Forwarded EXPLICITLY rather than left to the
            // spread above: the spread would carry the method and lose the
            // follow, which is the kind of gap nobody notices until an
            // answer stops scrolling for one of its three event kinds.
            toolCall: (call: AnswerToolCall) => {
              this._mutateSummonAnswers(() => handle.toolCall(call))
              this.scrollback?.scrollToBottom()
            },
            finishTools: (caused) => {
              this._mutateSummonAnswers(() => handle.finishTools(caused))
            },
            reasoning: (text: string) => {
              this._mutateSummonAnswers(() => handle.reasoning(text))
              this.scrollback?.scrollToBottom()
            },
            // A line the turn states about itself grows the block exactly as
            // a delta does, so it follows for the same reason — and it is
            // forwarded EXPLICITLY, like the two above: the spread would
            // carry the method and lose the follow, which is the gap nobody
            // notices until one of the four event kinds stops scrolling.
            notice: (state: BlockNoticeState) => {
              const drawn = this._mutateSummonAnswers(() => handle.notice(state))
              this.scrollback?.scrollToBottom()
              return drawn
            },
            steer: (...args) => {
              const drawn = this._mutateSummonAnswers(() => handle.steer(...args))
              this.scrollback?.scrollToBottom()
              return drawn
            },
            // `model` is forwarded, and it was not: this wrapper took two
            // parameters where the handle takes three, so the "answered by
            // <model>" provenance nocx-e6kn2 added could never be painted —
            // the value reached here and stopped. TypeScript cannot see it;
            // a function of lower arity is assignable.
            close: (
              status: 'success' | 'failure' | 'cancelled',
              error?: string,
              model?: string,
              usage?: Parameters<AnswerBlockHandle['close']>[3],
            ) => {
              if (this._liveAnswer?.el === handle.el) this._liveAnswer = null
              this._mutateSummonAnswers(() => {
                handle.close(status, error, model, usage)
                this._terminalizeSummonedAnswer(handle.el)
              })
              this.scrollback?.scrollToBottom()
            },
          }
        },
        // An unavailable-agent refusal is visible in the product, never only in
        // a log (AGENTS.md: a soft degrade the UI contradicts is how a
        // feature that does not exist survives a release).
        onRefusal: (message, refusedAnswer) => {
          if (this._liveAnswer && this._liveAnswer.el === refusedAnswer) {
            this._liveAnswer = null
            this.renderTargetChips()
          }
          this._discardRefusedSummonedAnswer()
          showToast({ level: 'warning', message })
        },
        onTurnEnd: () => {
          this.assistantChatActive = false
          this.renderTargetChips()
          this.refreshReadinessIfShown()
          if (!this._ownsSummonStack()) this.clearAutomaticFrozenFrame()
        },
        beforeAsk: () => {
          const issue = this.readiness?.cachedIssue
          const openSettings = this.hooks.onOpenAgentSettings
          if (issue) {
            showToast({
              level: 'warning',
              key: 'agent-ask-readiness',
              message: issue.text,
              ...(issue.fix && openSettings
                ? { duration: 0, actions: [{ label: issue.fix.label, onClick: openSettings }] }
                : {}),
            })
          }
          // A submission follows the persisted chat choice. The chip's
          // subsequent status read can finish while the answer is running.
          return this.assistantChatChange?.catch(() => undefined)
        },
        // Where a standing answer is managed, for the receipt the turn
        // draws when one is saved (nocx-2019q).
        openPermissions: () => this.hooks.onManagePermissions?.(),
        // A question's editor layer: the DOCUMENT-level surfaces only. The
        // shell highlighter and the completion surface stay with the shell
        // — prose is not a command and must not be painted as one — while
        // the vault chip, its candidate mark and the unresolved-redaction
        // field are language-agnostic and keep working, so an inserted
        // reference is still a chip and not raw text in a question.
        editorExtensions: () => documentLayer,
      })
      this.inputTargets.register(this.agentTarget)
      // The registry's active target is settled (the first registered —
      // shell). Track the id the editor wears so the next switch knows the
      // OUTGOING side of the draft swap.
      this.activeTargetId = this.inputTargets.active().id
      // The caret indicator + its toggle: the person's one explicit
      // switch. Clicking the chip (or ⌘/Ctrl+Enter) flips the active target;
      // the registry's notification repaints the label. Ordinary use
      // never touches it — it is the confirmation that Enter goes to the
      // shell (nocx-4wtlh).
      this.indicator = new TargetIndicator(() => this.toggleInputTarget())

      this.editor = new CommandEditor(
        {
          // The resolve half of ADR-0021, BEFORE the atomic handoff: a line
          // with references is resolved through vault.resolveLine; the
          // RESOLVED line goes to the PTY, the reference-intact line to
          // lifecycle history. A sealed vault or an unresolved name is
          // reported and the draft stays — never a silent send of a broken
          // line (the editor's beforeSubmit seam keeps the draft on
          // false). A plain line resolves SYNCHRONOUSLY (planSubmitSync) —
          // an ordinary Enter keeps its no-gap atomic handoff. A recalled
          // masked row is refused first: the draft stays and resolution
          // opens on the first chip (ADR-0021's consequence).
          beforeSubmit: (doc) => {
            if (!this._hasUsableSession) return false
            if (this.promptVault?.openResolution()) return false
            // THE ENTER DECIDES WHOSE LINE THIS IS (review round 6). Taken
            // here, synchronously, before any step that can wait — the vault's
            // resolution, the attempt round trip — because those steps finish
            // in whatever session is bound when they do, and a command belongs
            // to the one it was typed for.
            const origin = this._currentBind()
            const bind = this._bind
            // THE STARTUP THIS LINE WAS TYPED INTO (nocx-evj4b.1.8, P1). A
            // reference resolves over the wire, and by the time its verdict
            // lands the startup may have settled — so the decision must
            // remember what the composer WAS at the Enter, not read what the
            // session is now. Captured here, synchronously, like the origin.
            const startupAtEnter = this._bind.phase !== 'live' || this._awaitsFirstPrompt()
            const sync = planSubmitSync(doc)
            if (sync) {
              // ADR-0024 §1 (the projection bead nocx-u7uh.7): the typed-ssh
              // rewrite is integration-sensitive and is gated on the KERNEL
              // — rewriteAuthority() is true only at a live authenticated
              // prompt (lifecycle/state.ts), never on a stream latch. The
              // rewrite input (the launcher path and the per-attempt
              // environment id) is not available since the
              // shell.launcherCommand RPC was deleted with the marker
              // latch (nocx-u7uh.1), so the line goes out unchanged —
              // fail-open — until a rewrite input exists.
              return this.deferShellSubmissionUntilReady(sync, origin, startupAtEnter)
            }
            return planSubmit(doc, (line) => vault.resolveLine(line)).then((verdict) => {
              // The verdict resolves in whatever bind is current; this line
              // belongs to the one it was typed in (review round 10).
              if (this._bind !== bind) return false
              if (isSubmitFailure(verdict)) {
                this.reportSubmitFailure(verdict)
                return false
              }
              return this.deferShellSubmissionUntilReady(verdict, origin, startupAtEnter)
            })
          },
          submit: (doc: string, plan?: SubmitPlan) => this.submitFromComposer(doc, plan),
          // The composer's send control while a turn is being answered: the
          // SAME one owner a Stop from the block header, Escape or the ⋮ menu
          // reaches — reserve, one agent.cancel, settle from the reply.
          stopAnswer: () => {
            this.stopLiveAnswer()
          },
          // The session a submit belongs to, for the editor's in-flight token
          // (review round 10): a verdict that outlives its bind must not keep
          // the replacement's first Enter out.
          submitToken: () => this._bind,
          // A bare newline: the shell gets its keystroke and answers with a
          // fresh prompt. Deliberately not routed through the submit path —
          // no attempt is opened and no ledger record is written, because
          // nothing was executed (ADR-0024 §5).
          // BOTH OF THESE ARE SHELL BEHAVIOUR, and they run only when the
          // submission IS a shell command (nocx-oova). The TARGET declares
          // it — routesToShell, read through the registry, the same one
          // authority `handoffToShell` below consults — so there is no
          // per-mode boolean inside the editor and no second derivation of
          // "which mode am I in".
          //
          // A summoned editor is up while a command RUNS (nocx-92gfl), so a
          // bare CR must never enter that program. Ctrl-C is different: the
          // final two-key contract deliberately delegates it to the running
          // command's interrupt owner while leaving the assistant turn alone.
          // Before the summon the editor could only be up at a prompt, where
          // the shell target owned both behaviours directly.
          submitEmpty: () => {
            if (this.inputTargets?.active().routesToShell === false) return
            this.sendIntent({ kind: 'key', payload: 'enter' })
          },
          cancel: () => {
            const target = this.inputTargets?.active()
            if (target?.routesToShell === false) {
              // Ctrl-C never stops an assistant turn. In the one state where
              // an Agent composer sits over a running command, it delegates
              // to that command's existing interrupt owner and preserves the
              // half-typed question. Ordinary Ask still clears normally.
              if (this._summoned && this.hasRunningCommand()) {
                this.signalActiveCommand('interrupt')
                return false
              }
              return true
            }
            // The held commands go with the interrupt, but the rule lives at
            // the two places a Ctrl-C really passes — signalActiveCommand for
            // the signal a running command receives, and onSessionIntent for
            // the key at a prompt — never here, at a caller.
            // Ctrl-C at a prompt is a key intent to the SHELL — its line
            // editor discards the line and prints a fresh prompt. The runtime
            // owns its encoding. Over a RUNNING command the same key is an
            // interrupt addressed to the execution, which is the active
            // block's business and goes through the one owner of it.
            if (this.hasRunningCommand()) this.signalActiveCommand('interrupt')
            else this.sendIntent({ kind: 'key', payload: 'Ctrl+c' })
            return true
          },
          // The editor's own overlay/IME arbiters run first. An unclaimed
          // Escape then stops the current summoned turn through its answer's
          // exact Stop action and unwinds the summon; with no active turn it
          // keeps the prior dismiss-only behaviour.
          // The summoned turn first, then an ordinary one. The editor asks
          // its host before spending Escape on its own draft, and while the
          // assistant is writing the answer is what the key is for.
          onEscape: () => this.stopCurrentSummonedAnswerAndDismiss() || this.stopLiveAnswer(),
          // A taller editor is a shorter scrollback. Keep the bottom of the
          // transcript where it belongs — just above the editor — instead of
          // letting it slide underneath.
          resized: () => this.scrollback?.scrollToBottom(),
          /** Drive the completion and vault surfaces (the candidate's
           *  detection, the picker's passive filter). */
          onInputChange: (text) => {
            // A keystroke aborts the completion query in flight and starts a
            // fresh one (design §8.9.2); the ghost text re-anchors.
            this.completion?.onDocChanged()
            this.promptVault?.onDocChanged(text)
            // The grid settles to the height THIS text will run at —
            // measured while nothing is running, so Enter starts a command
            // whose geometry is already true (nocx-2v80t.3.50). The
            // measurement rides the next animation frame, however fast
            // the keystrokes come, and the submit flushes it early
            // (nocx-2v80t.3.55).
            if (this.scrollback?.mode === 'idle') this._schedulePromptPrediction()
          },
          /** A programmatic clear (submit, Esc, Ctrl-C): the vault surfaces
           *  hold stale findings over a cleared line. */
          onDocCleared: () => {
            this.promptVault?.reset()
          },
          /** '@' at a word start — the reference picker's passive trigger.
           *  Opening it closes the completion dropdown: the surfaces never
           *  stack (the mutual-exclusion rule). */
          onSecretPicker: (triggerPos) => {
            this.completion?.dismiss()
            this.promptVault?.onSecretPicker(triggerPos)
          },
          /** Up on the first line (or an empty draft): no further caret
           *  movement, so open the recall overlay (design §8.10 v6). */
          onUpAtTop: () => {
            void this.recall?.open('pane')
          },
          /** Tab opens the completion dropdown (§8.7's decided option 1). */
          onTab: () => this.completion?.open(),
          /** The save chord: a live receipt's primary action outranks the
           *  composition-time candidate; ⇧⌘S moves focus into the receipt
           *  for review. Returns whether anything was triggered (the editor
           *  consumes the chord either way). */
          onSave: (shift) => {
            // The chord acts on the NEWEST unanswered receipt; with none
            // open it falls through to the composition-time candidate.
            if (this.receipt) {
              if (shift) this.receipt.enterReview()
              else this.receipt.saveAll()
              return true
            }
            return this.promptVault?.saveCandidate() ?? false
          },
          /** Whether a commit performs the shell handoff (ADR-0004 §2
           *  step 1: the editor hides itself before anything is sent). The
           *  TARGET declares what it is (routesToShell); this reads the
           *  registry — the one authority — so the agent target's question
           *  keeps the editor on screen for the next one (nocx-wmy4). */
          handoffToShell: () => this.inputTargets?.active().routesToShell ?? true,
          settleAround: (mutate: () => void) => {
            const sb = this.scrollback
            if (sb) sb.settleAround(mutate)
            else mutate()
          },
          // ⌘/Ctrl+Enter: the explicit switch (ADR-0004 §3) — same flip as
          // clicking the caret indicator, and the only thing the chord
          // does. Asking is plain Enter with Ask active.
        },
        // The language is chosen HERE, not inside the editor. CommandEditor
        // must stay language-agnostic (ADR-0010 §Decision 3): the agent target
        // wants prose on this same surface, and an editor that defaults to
        // shell would have to be edited to gain one — exactly what ADR-0004
        // §3 exists to prevent. The seam (design §8.8) carries the layer: the
        // target supplies its extensions, the editor never hard-codes them.
        //
        // Only the STABLE layer is passed here. The target's own layer goes
        // through setTargetExtensions below, because it changes when the
        // person switches targets.
        [
          // The caret indicator (nocx-4wtlh): composed at the root, outside
          // the target's layer — it renders the registry's ACTIVE target, so
          // it belongs to neither target alone and must survive every swap.
          this.indicator.extension(),
        ],
      )
      // The layer of the target Enter goes to right now (shell at start).
      this.editor.setTargetExtensions(this.inputTargets.active().editorExtensions?.() ?? [])
      const startChat = async (model: string | null): Promise<void> => {
        if (this.assistantChatChange || this._liveAnswer !== null || !this.session) return
        const change = agentClient.newChat(this.session.sessionId, model)
        this.assistantChatChange = change
        this.renderTargetChips()
        try {
          await change
        } finally {
          this.assistantChatChange = null
          this.renderTargetChips()
        }
        this.refreshReadiness({ afterPending: true })
      }
      this.editor.configureModelPicker({
        // The catalogue the picker draws is the backend's one catalogue, asked
        // for fresh when the popover opens: `refresh` asks pi again, so a model
        // added in pi is there without a detour through Settings. The picker
        // shows a failure in place; nothing here navigates on its behalf.
        load: async (refresh) => {
          const answering = readiness.status?.answering
          const { agents } = await agentRecords.catalogue(refresh)
          return agents.find((agent) => agent.id === answering?.agentId)?.models ?? []
        },
        pick: (model) => startChat(model),
        newChat: () => startChat(null),
        openSettings: () => this.hooks.onOpenAgentSettings?.(),
        reportError: (error) =>
          showToast({
            level: 'warning',
            message: error instanceof Error ? error.message : String(error),
          }),
      })
      // Shell is active at start, so this paints the chip's absence — the
      // state a Run pane is in, and the one the row was built for.
      this.renderTargetChips()
      this.editor.mount(target)
      // ADR-3kqrem7v: running controls live in the shared one-line header.
      // Whatever this pane's where-sources already know — a reconnect can
      // land here with the session's home already resolved by another
      // pane on the same session (nocx-9bpeq.16). `_syncWhereSources`
      // (called from every environment view) covers the rest.
      this.editor.setWhereFacts({ home: this.currentHome(), branch: this.branchSource?.branch() })
      this.completion.attach(this.editor, this.editor.root)
      this.promptVault = new PromptVaultController({
        editor: this.editor,
        vault,
        report: (level, message) => showToast({ level, message }),
        requestSetupDialog: () => this.hooks.onSetupVault?.(),
        requestCreateSecret: (name) => this.hooks.onCreateSecret?.(name),
      })
      this.promptVault.mount()
      // ── Recall overlay (Provenance Recall, design §8.10) ────────────────
      // The history palette above the prompt. Rows are served by the store
      // over the control plane (history.query, source=store); when the
      // store cannot answer, the overlay falls back to the in-memory ledger
      // with source=session, which the panel labels "this session only" —
      // presenting one session as all history is the same lie as marking
      // every command green. The editor's key arbiter gives the overlay
      // first refusal while it is open; navigating previews into the editor,
      // and Enter TAKES the command into the line without running it — the
      // overlay never reaches a submit path (nocx-w7h.5, reversed by the
      // owner 2026-08-19; the reasoning is on the module's header comment).
      // The SHELL's recall corpus is the persistent store — cross-session,
      // with rungs and coverage; a question is not a command and never
      // enters the store, so the agent recalls its own recorded corpus by
      // default (the lookup below). Registered per target id beside the
      // registry, exactly as the targets themselves are.
      this.targetRecall.set('shell', async (scope, text) => {
        try {
          const page = await queryHistory(
            this.client,
            scope,
            this._cwd,
            this._host,
            text,
            this.pane.paneId,
          )
          // A command run in THIS session comes back as it was run, not as
          // the store had to keep it (nocx-xkve.4). Recall only — the
          // completion provider above keeps reading the store, so ghost
          // text and candidates stay masked.
          return withSessionText(page, this.ledger)
        } catch {
          return queryLedgerHistory(
            this.ledger,
            text !== undefined && text !== '' ? 'everywhere' : scope,
            this._cwd,
            this._host,
            text,
            this.pane.paneId,
          )
        }
      })
      this.recall = new RecallOverlay({
        editor: this.editor,
        // The recall corpus is the ACTIVE target's (nocx-4ff.7): the
        // shell's commands and the agent's questions are different corpora
        // and must not interleave. The shell's is the persistent store
        // (with the ledger fallback), registered below; a question never
        // enters the store, so the agent — and any target without a
        // registration — recalls its own recorded corpus (target-state).
        // The lookup is keyed by the registry's id, never a branch on it.
        query: (scope, text) => {
          const active = this.inputTargets!.active()
          const corpus = this.targetRecall.get(active.id)
          return corpus
            ? corpus(scope, text)
            : Promise.resolve(
                queryTargetHistory(
                  this.targetState.history(active.id),
                  scope,
                  this._cwd,
                  this._host,
                  text,
                ),
              )
        },
        // A recalled masked row cannot run as written (ADR-0021): the
        // overlay reports the row's redaction spans every time it places
        // text in the editor (preview, insert, draft restore), the editor
        // renders them as unresolved chips, and the beforeSubmit seam
        // refuses to run the command while any remain — opening resolution
        // on the first chip. This is the door people will actually walk
        // through: nobody plans to store a secret in advance, they hit a
        // command that cannot run.
        onDocContent: (doc, redactions) =>
          this.promptVault?.onRecalledRow(
            redactions.map((r) => ({ from: r.start, to: r.end, kind: r.kind })),
          ),
      })
      this.recall.mount(this.editor.root)
      // ONE arbiter chain (design §8.9.4 — three surfaces, one keyboard),
      // and the OWNERSHIP it implements, stated as decisions rather than
      // as an evaluation order (nocx-mlm7 — the third instance of two
      // surfaces owning one input; the order alone reads as accident and
      // regresses):
      //
      //   - The explicit recall shortcut (Ctrl/Cmd+R) opens recall from
      //     anywhere — even under an open dropdown or picker — and while
      //     recall is open, its keys (arrows, Enter, Esc, typing) belong
      //     to it. Opening any surface closes the others: the surfaces
      //     never stack.
      //   - The vault picker, while open, owns its keys (arrows, Enter,
      //     Tab, Esc): completion is dismissed under it.
      //   - While the completion dropdown is open with a selectable list,
      //     bare ArrowUp/ArrowDown belong to IT — its footer says
      //     "↑ ↓ to navigate". Recall's bare-Up gesture (up at the top of a
      //     single-line draft opens recall) therefore applies only when no
      //     such dropdown is open; completion.ownsArrows is the same
      //     decision in both places. The gesture is NOT removed, and the
      //     dropdown is NOT closed early to make room for it — the keys
      //     are the dropdown's while it is open.
      //   - Esc closes exactly one surface per press, in the same order:
      //     recall, picker, completion.
      this.editor.setKeyArbiter((e) => this.arbitrateEditorKey(e))

      if (signal.aborted) {
        this.recall?.destroy()
        this.recall = null
        this.completion?.destroy()
        this.promptVault?.destroy()
        this.promptVault = null
        this.completion = null
        this.editor.dispose()
        this.scrollback.dispose()
        this.paneContext?.remove()
        this.paneContext = null
        this._readyResolve(false)
        return
      }
      this._lifecycleChangeUnsub = this.lifecycle.onChange(() => {
        // The running fact makes the command the owner (hasRunningCommand);
        // the prompt_ready fact ends it. Either one closes the interval a
        // submitted command's write opened (nocx-atpw5.1.20).
        if (
          this.lifecycle.state.kind === 'running' ||
          this.lifecycle.state.kind === 'prompt_ready'
        ) {
          this._submittedAwaitingStart = false
        }
        this._syncPaneWaiting()
        this._syncLifecycleOwnership()
        // A START MUST NOT LEAVE THE KEYBOARD UNCLAIMED. The commit focuses
        // the grid synchronously, but the editor's display:none host and the
        // live region's move are both focus-changing DOM operations between
        // that handoff and this fact. If focus is on <body> now, the command
        // is running and the letters typed before the deferred focusGrid
        // repair have no owner — the Enter after them is kept and the letters
        // are not (nocx-1ebrs.66.1.16). Repair only <body> or the grid; a
        // control's focus is its own (see takeKeyboardToGridAfterSubmit).
        if (this.lifecycle.state.kind === 'running') this.takeKeyboardToGridAfterSubmit()
        this._releaseDeferredShellSubmissions()
        // An integrated pane is settled by its authenticated lifecycle fact,
        // not by the non-authoritative promptBoundary observation. Without
        // this, a session that awaited integration never settles before the
        // backstop and background activity is discarded.
        if (this.lifecycle.state.kind === 'prompt_ready') this._settle()
        // A conventional terminal stays unstructured: the scrollback-block
        // model never takes over (ADR-0024 §4). Conventional means no live
        // authenticated domain — Native, Lost, and a Desynchronized domain
        // (decision 9: a desynchronized domain is not live; its terminal
        // stays visible and its events are quarantined). With a live domain
        // (prompt_ready / running) the command cycle owns the live region —
        // beginBlock, freezeFromAttempt and the fullscreen path — and an
        // unconditional setUnstructured here tore that layout down on every
        // fact, so no block ever showed (nocx-u7uh.25). A handover — the
        // parent suspended for the ssh handshake, or the child's domain
        // closed and the parent has not yet reclaimed the lane — is NOT
        // conventional: the lane still has a domain waiting below, and
        // dropping the structure there is what showed the previous
        // attempt's output as one continuous terminal (nocx-mlyu).
        if (
          fallsToConventionalGrid(
            shellStateFromLifecycle(this.lifecycle.state, this.lifecycle.domainStack),
          )
        ) {
          this.scrollback?.setUnstructured()
        } else if (this.lifecycle.state.kind === 'prompt_ready') {
          // A ready prompt with a live domain presents the structured idle
          // layout (nocx-u7uh.27): the block model is the presentation an
          // integrated session is entitled to (ADR-0024 §4), and nothing
          // else would move the pane off the conventional grid it was left
          // in — the first prompt after integration, or the prompt after a
          // desynchronized episode comes back, used to stay flat until the
          // first command opened a block. setIdle declines while an
          // alt-screen program owns the pane.
          this.scrollback?.setIdle()
        } else if (
          this.lifecycle.state.kind === 'running' &&
          this.lifecycle.state.attempt.state === 'open' &&
          this.scrollback &&
          this.scrollback.mode !== 'running' &&
          this.scrollback.blockManager.runningBlock?.attemptId === this.lifecycle.state.attempt.id
        ) {
          // Readiness can retain an open attempt while collapsing its live
          // presentation. A later running fact restores that same binding;
          // projections must not open the block twice. New attempts still
          // enter through the projection, and fullscreen keeps its own guard.
          this.scrollback.setRunning()
        }
      })

      // ── The disposable projections (ADR-0024 §5–§7, bead nocx-u7uh.7) ──
      // The ledger, history and the block model consume the kernel and hold
      // no lifecycle state of their own: on every kernel change the
      // projections reconcile from state. The block port is the DOM half;
      // the history port persists ONLY completed app-owned records — a
      // shell-originated attempt's line, which may carry a literal
      // password, opens no ledger record and persists nowhere (the
      // command-text decision this bead owns).
      this._projections = new LifecycleProjections(
        this.lifecycle,
        this.ledger,
        // THE CELL MODEL THIS MOUNT BUILT, not a later pane's model, and that is the
        // whole of nocx-ht15k. Every callback below needs a cursor line, and
        // reading the FIELD made them wait for mount to publish it — which
        // happens only after `_bindSession` returns. For a pane that opens
        // its own session that window is empty, because the backend replays
        // a session's lifecycle facts the instant its subscriber lands and a
        // fresh shell has none yet. A RECLAIM has a whole projection waiting,
        // and since nocx-k6p18.6 the reclaiming bind AWAITS the write barrier
        // over the recovered scrollback before it returns — so the replayed
        // `running` fact of the command that never stopped arrived while the
        // field was still null, every callback below refused it, and
        // LifecycleProjections.pump had already recorded the attempt in
        // `_bound`, so nothing ever opened the block again. The person who
        // came back to their pane held the session and could not see the work
        // (the same shape as nocx-07cf4, which moved onCwd/onTitle above the
        // bind for the same window).
        //
        // There is exactly one cell model per TerminalContent. This closure
        // reads it through the same content instance as the port, so a bind
        // cannot accidentally use another pane's accepted screen.
        {
          bindBlock: (attempt) => {
            // The authenticated start opens the card; its output coordinates
            // arrive independently from the backend screen anchor.
            this._openAuthenticatedBlock(attempt)
          },
          openBlock: (attempt) => {
            // A shell-originated attempt: the block gives a native-mode
            // command structure; output coordinates still come from backend.
            this._openAuthenticatedBlock(attempt)
          },
          freezeBlock: (attempt) => {
            // ADR-0024 §7: the freeze is authorized only by the authenticated
            // completion (kernel derivation). The block closes on screen when
            // the backend's block.closed for it has also arrived
            // (nocx-2v80t.3.27).
            if (!this.scrollback) return
            if (!kernelFreezeBlock(attempt, attempt.domain)) return
            this.scrollback.freezeFromAttempt(attempt, this.currentScreenCursorRow())
          },
          abandonBlock: (attempt, sessionGone) => {
            // The attempt went unknown (loss, closure, native escape): the
            // block freezes as abandoned — never successful — and closes on
            // screen on the backend's block.closed, unless the pane let the
            // session go and nobody is left to send it.
            if (!this.scrollback) return
            this.scrollback.abandonAttempt(attempt, this.currentScreenCursorRow(), sessionGone)
          },
          settleWithoutBackend: () => {
            this.scrollback?.blockManager.settleWithoutBackend()
          },
          enterBlock: () => {
            // The far session began: the local `ssh` block ends here with
            // no exit status — the process is alive and reports its own at
            // the local D (nocx-95kt) — and the running slot is freed for
            // the far host's blocks. Wired here for the first time: the
            // block manager has always had freezeEntered and nothing ever
            // called it, so every ssh block ran forever (nocx-z5k9).
            if (!this.scrollback) return
            this.scrollback.enterBlock(this.currentScreenCursorRow())
          },
          abandonPending: () => {
            // The block opened at the submit and its domain ended before any
            // attempt arrived — `exit` is the case, and the start frame it
            // would have needed dies with the shell (nocx-mlyu). Nothing can
            // complete it, so it freezes as unknown rather than climbing.
            if (!this.scrollback) return
            this.scrollback.abandonUnbound(this.currentScreenCursorRow())
          },
          parkBlock: (attempt) => {
            // The editor is back while the attempt is still open: the block
            // stops claiming to run and claims no outcome either — the
            // attempt is the authority for how it ends, and nobody has
            // reported one (ALX-2804).
            this.scrollback?.blockManager.parkBlock(attempt.id)
          },
          unparkBlock: (attempt) => {
            // The attempt's running fact came again after the editor had:
            // the same block, never a second one (ALX-2804).
            this.scrollback?.blockManager.unparkBlock(attempt.id)
          },
        },
        (rec, attempt) => {
          this.bindHistoryAttempt(attempt.id, rec.id)
          const sessionId = this.session?.sessionId
          if (!sessionId) return
          void this.client
            .call<LedgerBind>('ledger.bind', {
              envelope: {
                // attempt.id is the server identity used to create the row
                // here; rec.id is only a renderer-local record counter.
                id: attempt.id,
                sessionId,
                cwd: rec.cwd || '/',
                kind: 'shell',
                intent: rec.command,
                sensitivity: 'normal',
                clientSeq: 0,
                attemptId: attempt.id,
              },
              facts: {},
            })
            .then((ack) => this._confirmAgentSeat(attempt, ack))
            .catch((error: unknown) => {
              log.warn('nocx: ledger bind failed', {
                attempt: attempt.id,
                error: String(error),
              })
            })
        },
        // A command whose authenticated outcome reached the projections and
        // found no ledger record to carry it (nocx-2vb9y). Not repaired here:
        // a repair that guessed a record would be the guess nocx-td6d4.10
        // removed.
        //
        // `at: 'complete'` is the one that costs a finished command its
        // history row and its notification, so it is also the one the PERSON
        // must be able to see: the block freezes with its exit status either
        // way, and a log the user never reads is exactly the soft degrade
        // AGENTS.md refuses. The other two are diagnosis — they say how far
        // the command got — and belong in the log alone.
        (report) => void this._reportUnattributedCommand(report),
      )
      this._projections.attach()

      // The running command names the tab, and the projections reconcile
      // the ledger from the kernel: a completion (or any attempt
      // transition) recomposes the title AFTER the ledger has been
      // re-read — subscriber order is the mechanism, this listener is
      // registered after the projections' own.
      this._titleReconcileUnsub = this.lifecycle.onChange(() => this.pushTitle())
      // A restore that could not reach the store is tried again when the
      // socket comes back. The report fires once per reconnect, after every
      // attach has settled, so this cannot run against a half-open
      // connection — and restorePast is a no-op once the past is drawn.
      this._ledgerReconciledUnsub = this.client.dispatcher.subscribe(
        'ledger.reconciled',
        (params: unknown) => {
          if ((params as LedgerReconciled | null)?.paneId === this.pane.paneId) {
            void this._refreshReconciledBlocks()
          }
        },
      )
      this._restoreRetryUnsub = this.client.onReconnectResult(() => {
        void this.restorePast()
        void this._refreshReconciledBlocks()
        // Notifications are not replayed after a socket outage. Refresh every
        // mounted command block from its durable rows so output produced while
        // disconnected is painted even when restorePast has already run.
        //
        // A LARGE BLOCK GIVES ITS BODY BACK FIRST (ADR-y45sp41c). Its reserved
        // height stays — that is the row count in its metadata — and the
        // visible page is read next, so the reconnect does not queue five
        // hundred whole bodies and the person's screen is filled from what is
        // on it outward. A small block keeps what it has: one page would be
        // its whole body anyway.
        const entryIds = [
          ...new Set([
            ...(this.scrollback?.blockManager.storedRowEntryIds() ?? []),
            ...this._blockIndex.keys(),
            ...this._restoredRows.keys(),
          ]),
        ]
        for (const entryId of entryIds) {
          const rows = this._storedRowsOf(entryId)
          if (
            rows?.rowCount !== undefined &&
            rows.rowCount > LAZY_BLOCK_ROWS &&
            // A RUNNING block keeps its body and its reservation. Resetting it
            // would leave the live painter with no lines, and its reserve:false
            // body has no spacers to keep the height; the reconnect's
            // revalidation refreshes what grew (ADR-ywzcpbqe).
            rows.sealed !== false
          ) {
            // A LARGE block gives its body back: the coordinates and the
            // reserved height stay, and what is on screen is read at the next
            // step. A short block is one page already and keeps what it has —
            // blanking five hundred small blocks would be a repaint the
            // person did not ask for, and it is not what the memory bound
            // needs.
            this._paintBlockRows(entryId, { ...rows, lines: [] }, true)
            continue
          }
          if (rows === undefined) {
            // A block that never read its rows (the outage began while it
            // was running) has no reservation to paint into. Its durable rows
            // are what the person is owed, so it is read now.
            void this._refreshBlockRows(entryId)
          }
        }
        void this._revalidateMountedBlockRows(entryIds)
        this._loadVisibleBlockRows()
      })
      // A returning socket may be a returning BACKEND, whose endpoints and
      // roles are not the ones this pane last read. The report fires once
      // per reconnect, after every attach has settled, so the refresh
      // cannot race a half-open connection.
      this._readinessRetryUnsub = this.client.onReconnectResult(() => {
        if (this.inputTargets?.active().id === this.agentTarget?.id) this.refreshReadiness()
      })

      // A local terminal presents its grid from the start. A new SSH pane
      // keeps its grid collapsed until the shell supplies a layout.
      this._syncLifecycleOwnership()
      if (this.sshOpts === undefined) this.scrollback?.setUnstructured()

      // ── Focus bounce (P0-4) ────────────────────────────────────────────
      target.addEventListener('focusin', () => {
        if (!this.editor?.isVisible) return
        // A press on a frozen block focuses the block (it is a tab stop), and
        // bouncing the focus back to the editor right then made CodeMirror
        // reclaim the document selection: no drag over block output could
        // select anything (nocx-zg3k3.15.3). Inside a pointer gesture the
        // bounce waits for the gesture's end (settleDeferredBounce).
        if (this._selectionGestureLive) {
          this._bounceAfterGesture = true
          return
        }
        this.bounceFocusToEditor()
      })

      // Click anywhere on the editor card and the prompt takes focus — the
      // card's padding and chrome are all "the prompt" as far as a user is
      // concerned. Except a control the user clicked ON PURPOSE: the vault
      // offer's name field and its buttons live inside this root, so an
      // unconditional focus() bounced the caret straight back to the prompt
      // and the field could not be typed into at all. Same guard the keydown
      // path uses — a nested form control owns its own focus and its own
      // keys.
      this.editor.root.addEventListener('click', (e) => {
        const target = e.target as HTMLElement | null
        if (target?.closest('input, textarea, select, button')) return
        this.editor?.focus()
      })

      this._globalKeydown = (e: KeyboardEvent) => {
        // Read the flag the chrome set, not the class it rendered (nocx-fttm).
        if (!target.isConnected || !this._active || isSudoPasswordControl(e.target)) return
        if (e.key === 'Escape' && (e.defaultPrevented || e.isComposing || e.keyCode === 229)) return
        if (this._bounceOnKey && !['Shift', 'Control', 'Alt', 'Meta'].includes(e.key)) {
          const copying = (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'c'
          if (!copying) {
            this._bounceOnKey = false
            this.bounceFocusToEditor()
          }
        }
        if (
          (e.ctrlKey || e.metaKey) &&
          e.shiftKey &&
          !e.altKey &&
          e.key.toLowerCase() === 'a' &&
          this.grantsAvailable() &&
          this.grantCurrentSelection()
        ) {
          e.preventDefault()
          e.stopPropagation()
          return
        }
        if (this.scrollback && this.scrollback.selectedBlockId !== null) {
          if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
            e.preventDefault()
            this.scrollback.deselectBlocks()
            if (this.editor?.isVisible) {
              this.editor.focus()
              this.editor.insertText(e.key)
            }
            return
          }
          if (e.key === 'Escape') {
            this.scrollback.deselectBlocks()
            e.preventDefault()
            return
          }
        }
        // ── Ctrl+C is addressed to the ACTIVE BLOCK (nocx-23rph) ────────
        //
        // Today the key reaches a running command only as the byte 0x03 on
        // the data plane, which means only while the grid holds the
        // keyboard: click a frozen block, another pane, the chrome, and the
        // same key stops the same command no longer. The address is the
        // pane's one execution, not whoever has focus — so this branch
        // covers the gap and nothing else.
        //
        // FOUR THINGS KEEP THEIR CTRL+C, and each is somebody else's owner
        // of the same keystroke (AGENTS.md: two surfaces may never own one
        // input):
        //
        //  - a live selection in this pane's scrollback while it owns focus:
        //    Ctrl+C is COPY; stale text after focus moves is not.
        //  - somebody else's text control: its own handler owns the key;
        //  - the editor on screen: its own handler clears the draft and
        //    decides about the pty from the active target (see `cancel`);
        //  - the live input element with the editor hidden: it already sends
        //    the interrupt intent. Signalling
        //    here as well would be a second interrupt nobody asked for.
        //
        // With nothing running there is no addressee and the key is left
        // alone — signalActiveCommand is the one owner of that check too.
        if (e.ctrlKey && !e.metaKey && !e.altKey && (e.key === 'c' || e.key === 'C')) {
          if (!this.hasRunningCommand()) return
          const active = document.activeElement
          const sel = window.getSelection()
          // Ctrl+C remains copy only for a live selection in this pane that
          // no other surface has taken the focus away from. The anchor and
          // focus nodes tie the selection to this pane; once focus moves to
          // chrome or a menu, stale scrollback text cannot swallow the
          // interrupt.
          //
          // "No other surface" includes the BODY, and that is not a
          // technicality: claiming a selection for the scrollback releases
          // the composer's focus and puts nothing else in its place
          // (nocx-45vkz — blurring an editing host is itself a selection
          // change on WebKit, so the claim is re-asserted there rather than
          // assumed). The person who just dragged across a running command's
          // output has focus on the body and a live highlight in front of
          // them; answering their Ctrl+C with a SIGINT would be the worst
          // reading of the gesture available.
          const scrollbackArea = this.scrollback?.scrollbackArea
          const focusElsewhere =
            active !== null && active !== document.body && scrollbackArea?.contains(active) !== true
          const selectionOwnedByFocus =
            sel !== null &&
            !sel.isCollapsed &&
            sel.toString() !== '' &&
            sel.anchorNode !== null &&
            sel.focusNode !== null &&
            scrollbackArea?.contains(sel.anchorNode) === true &&
            scrollbackArea.contains(sel.focusNode) &&
            !focusElsewhere
          if (selectionOwnedByFocus) return
          if (isTextEntry(active, this.scrollback?.terminalLiveContainer)) return
          if (this.editor?.isVisible && active && this.editor.rootContains(active)) return
          if (active && this.scrollback?.terminalLiveContainer.contains(active) === true) return
          e.preventDefault()
          this.signalActiveCommand('interrupt')
          return
        }
        // Paste (Cmd/Ctrl+V) follows the same ownership policy: a frozen
        // block or scrollback hands the gesture to the command editor, while
        // a focused text control — including the terminal input element — keeps
        // its native paste. The generic isTextEntry guard intentionally has
        // no terminal-surface carve-out here. When the overlay is open, its
        // arbiter runs before this document listener on the editor's own keys
        // and decides first; when the editor itself has focus this branch is
        // skipped and the editor's own paste path runs.
        // Focus-only, deliberately: leave the keydown uncancelled so the
        // browser emits its paste event at the now-focused editor and CM6's
        // own paste inserts at the caret — reading the clipboard here would
        // bypass CM6 and fight the gesture.
        if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'v') {
          if (isTextEntry(document.activeElement)) return
          if (this.editor?.isVisible) {
            this.scrollback?.deselectBlocks()
            this.editor.focus()
          }
          return
        }
        // The focused composer handles its own Escape. From elsewhere in the
        // pane, an unclaimed Escape stops the accepted answer and thaws the overlay.
        if (e.key === 'Escape' && this._summoned) {
          const active = document.activeElement
          if (isTextEntry(active, this.scrollback?.terminalLiveContainer)) return
          if (hasOpenOverlays()) return
          if (document.querySelector('.ui-context-menu')) return
          const handled = this.editor?.isVisible
            ? this.editor.handleExternalEscape(e)
            : this.stopCurrentSummonedAnswerAndDismiss()
          if (handled) e.preventDefault()
          return
        }
        // AN ORDINARY ANSWER IS STOPPABLE FROM THE KEYBOARD TOO
        // (nocx-hp8p2.14). The branch above is the summoned turn; this is
        // the same gesture when no summon stack is on screen, and without it
        // Escape did nothing at all while the assistant was writing. It runs
        // BEFORE the editor's own Escape, which would otherwise clear the
        // draft and report the key as handled while the answer kept
        // streaming — but only while a turn is actually live, so an idle
        // Escape still belongs to the draft. A chat put away behind its chip
        // is a summon stack too (`_ownsSummonStack`): asking `_summoned`
        // alone let an Escape from the chip's own button stop a hidden turn
        // the person had only stowed away (ALX-3364).
        if (e.key === 'Escape' && !this._ownsSummonStack() && this._liveAnswer !== null) {
          const active = document.activeElement
          if (isTextEntry(active, this.scrollback?.terminalLiveContainer)) return
          if (hasOpenOverlays()) return
          if (document.querySelector('.ui-context-menu')) return
          if (this.stopLiveAnswer()) {
            e.preventDefault()
            return
          }
        }
        // Escape with the editor on screen but out of focus: the editor's
        // own capture listener only sees keys that traverse its surface, so
        // after a click elsewhere — a frozen block, the scrollback, the
        // chrome — the key never reaches it and the draft survives an
        // Escape, which reads as "Esc does nothing". The same rescue policy
        // as the typing path below: somebody else's text control keeps its
        // Escape (an input clears itself, a dialog closes itself), the
        // overlay stack owns Escape while a modal is up, and the block
        // action menu closes itself. The editor routes the key through its
        // own decision order — the recall arbiter first, so an open overlay
        // dismisses and restores its captured draft instead of having the
        // draft cleared under it. When the editor itself has focus this
        // branch is skipped by the rootContains guard and the editor's own
        // handling (which stops propagation) decides.
        if (e.key === 'Escape' && this.editor?.isVisible) {
          const active = document.activeElement
          if (active && this.editor.rootContains(active)) return
          // A click on the live grid parks focus in the terminal input
          // element — the terminal's own surface, not somebody else's
          // field: while the editor is up the grid is read-only dead
          // space, so the rescue runs here too (when the editor is hidden
          // this branch never runs and the key reaches the shell as
          // before).
          if (isTextEntry(active, this.scrollback?.terminalLiveContainer)) return
          if (hasOpenOverlays()) return
          if (document.querySelector('.ui-context-menu')) return
          if (this.editor.handleExternalEscape(e)) e.preventDefault()
          return
        }
        if (!this.editor?.isVisible) return
        if (e.key.length !== 1 || e.ctrlKey || e.metaKey || e.altKey) return
        const active = document.activeElement
        if (
          active &&
          (this.scrollback?.terminalLiveContainer.contains(active) ||
            this.editor.rootContains(active))
        )
          return
        // Somebody else's text control has the focus — the tab strip's filter, a
        // settings field, a dialog. This handler is on `document`, so it sees
        // every keystroke in the window, and the rescue it performs (pull focus
        // into the prompt so typing "just works" after a click on the pane) is
        // exactly wrong when the user is deliberately typing somewhere else: the
        // first character lands in the field, focus jumps, and the rest goes to
        // the shell. Whitelisting the editor and the grid was not enough, because
        // any control OUTSIDE the terminal is equally not ours.
        if (isTextEntry(active)) return
        // A control the user deliberately focused keeps its keys. The rescue
        // is for a click on the pane followed by typing; a focusable control
        // — something a user could have TABBED to — is the opposite of a pane
        // click, and stealing its keys breaks the control: Space on a focused
        // button must activate the button, never type into the prompt
        // (nocx-nak2 — the Section disclosure's Space, and every button's,
        // was being eaten; the disclosure is operable with Enter and Space
        // only because this stands down).
        // `[tabindex]:not([tabindex="-1"])` is this repository's existing
        // spelling of "focusable by the user" — page.tsx, prompt.tsx and
        // dialog.tsx all use it, and AD-8 says the concept gets one owner.
        // A bare `[tabindex]` would also match tabindex="-1", which is
        // programmatically focusable and NOT tabbable: the tab strip's
        // roving items and CollectionRow's inactive rows carry it, and
        // matching them would stand the rescue down exactly when a user
        // clicked a tab and started typing — the case it exists for.
        if (
          active !== null &&
          active.matches(
            'button, select, a[href], [role="button"], [tabindex]:not([tabindex="-1"])',
          )
        )
          return
        // Focus-only, deliberately. The keydown's target was fixed when it was
        // dispatched — this keystroke started outside the editor, so the event
        // never reaches the editor's own keydown listener. The design contract
        // is: move focus synchronously, then leave the browser's native
        // insertion uncancelled, and let the character arrive as the native
        // default action of the keydown that is still in flight — it targets
        // whatever is focused when it runs, which is the contentDOM this
        // focus() just made active. So this path must NOT do what the block
        // path above does: preventDefault() would throw the native insertion
        // away, and insertText() on top of it would risk a second copy of the
        // same character. The asymmetry is the point — the block path's event
        // target is a block, never an editing host, so it has no native
        // insertion to lean on. (How faithfully the native path lands is
        // engine-dependent and is verified in a real browser, not in jsdom,
        // which performs no native insertion at all.)

        this.editor.focus()
      }
      document.addEventListener('keydown', this._globalKeydown)

      // A PRESS OUTSIDE A BLOCK ENDS A BLOCK SELECTION — and the live grid is
      // outside it (ADR-0091): the region is a running block's body in the DOM
      // now, so `closest('.cmd-block')` alone would report the terminal's own
      // surface as a block and leave a selection standing through a press meant
      // to take the terminal back. The question is which surface the press is
      // for, and `insideLiveRegion` is its one answer.
      this.scrollback?.scrollbackArea.addEventListener('mousedown', (e) => {
        if (insideLiveRegion(e.target) || !(e.target as HTMLElement).closest('.cmd-block')) {
          this.scrollback?.deselectBlocks()
        }
      })

      // DOM block copy-on-select runs at the end of the selection gesture
      // (copyScrollbackSelection, from onSelectionPointerUp), not on a
      // mouseup here: the release can land outside this area when the layout
      // moves under a selection in progress.

      // ── The authenticated lifecycle (ADR-0024 §6, decision 7) ──────────
      // The published fact is the ONLY input to the lifecycle kernel: no
      // stream sequence reaches it, and the eslint Rule 9 boundary forbids
      // the import that would create a path. The backend routes facts to
      // this session's lane; the kernel adopts the first lane and rejects
      // the rest.
      // Title and cwd are restored only from backend-owned full-frame state.
      // The at-most-once effect channel is not a replay source, and this pane
      // never parses terminal bytes to reconstruct either value.

      // The session and everything hanging off it. Extracted so it can run
      // again: a reconnect rebuilds exactly this and nothing above it.
      //
      // A pane that needs recovery still mounts so the attach card or the
      // connection head can lead to a working session. An abandoned bind
      // ('aborted') takes the pane down.
      if ((await this._bindSession(signal, 'first')) === 'aborted') return
      this._completeMount()
    } catch (err) {
      // Vault-sealed errors should surface as Unlock dialog, not generic error.
      if (this._isVaultSealed(err)) {
        this.hooks.onVaultSealed?.()
        this._readyResolve(false)
        return
      }
      this._showStartError(err)
      if (!this.restoredOpenCancelled) {
        log.error('nocx: terminal content failed', { error: String(err) })
      }
    }
  }

  /** Everything a pane does once a session is BOUND, exactly once (nocx-61bl1).
   *
   *  This used to be the second half of `mount()`, below the first bind, and
   *  that placement was the defect: a pane whose first open failed left
   *  `mount()` at its `catch`, so the Retry that later bound a session never
   *  ran any of it. The recovered terminal looked alive and was deaf — a click
   *  on the grid did not take the keyboard, ⌘/Ctrl+Enter summoned nothing, the
   *  block menu never opened, links and lazy rows were never installed, and
   *  no selection handler was ever registered.
   *
   *  So it is one idempotent step both paths take after a bind, and the guard
   *  is on the step rather than on its callers: a retry that binds and a
   *  first mount that binds must not wire the document twice.' */
  private _completeMount(): void {
    if (this._mountCompleted) return
    this._mountCompleted = true
    const target = this._paneTarget
    const painterSurface = this._painterSurface
    const editor = this.editor
    if (target === null || painterSurface === null || editor === null) return

    // ── Clipboard ────────────────────────────────────────────────────
    // Live-cell selection copies through the backend-frame selection
    // gesture above. DOM block selection uses the document selectionchange
    // listener installed during mount; the painted grid has no DOM-text owner.

    // A read started for a command must never fall through to a running program.
    const doPaste = async () => {
      const composer = editor.isVisible
      try {
        const text = await this.clipboard.readText()
        if (!text || this._disposed || editor.isVisible !== composer) return
        if (composer) {
          editor.insertText(text)
          return
        }
        if (text.includes('\n') && this._bufferType === 'normal') {
          const confirmed = await showConfirm(
            t('ui.confirm.pasteMultiline', 'Paste multi-line text?'),
            confirmLabels(t('ui.confirm.paste', 'Paste'), t('ui.confirm.cancel', 'Cancel')),
          )
          if (!confirmed) return
        }
        this.onSessionIntent({ kind: 'paste', payload: text })
      } catch (e) {
        console.warn('nocx: clipboard read failed (paste)', e)
      }
    }

    // A RIGHT-CLICK IS NOT A PASTE (nocx-a9x6u, owner 2026-11-08). It was
    // one here, on the whole pane: the clipboard landed in the editor or in
    // the running program, which is a destructive answer to a gesture people
    // make while aiming at something else. Paste stays on the chord (and on
    // the middle button); nothing in the pane pastes on this one.
    //
    // ON A BLOCK it opens that block's OWN menu, the one behind its ⋮, at
    // the pointer — the block decides which rows it offers (`items()` in
    // scrollback/blocks.ts, which is why this asks the block rather than
    // listing anything here), so a running block offers Stop and a finished
    // one offers copy/wrap.
    //
    // A FULL-SCREEN PROGRAM THAT REPORTS THE MOUSE KEEPS ITS RIGHT-CLICKS.
    // The press and release are already on their way to it as pointer
    // intents (IntentInput, from the grid's own listeners); what the pane
    // must not do is put a menu over the program's screen. The live region
    // is a RUNNING BLOCK'S BODY (ADR-0091), so `closest('.cmd-block')` would
    // claim it — `insideLiveRegion` is the one answer to "is this the
    // terminal's surface".
    target.addEventListener('contextmenu', (e: MouseEvent) => {
      // The native menu is never ours, in either case: a WebView's own
      // Reload/Inspect entries over a terminal are chrome nobody asked for.
      e.preventDefault()
      if (this.mouseReporting && insideLiveRegion(e.target)) return
      if (
        editor.isVisible &&
        e.target instanceof Element &&
        e.target.closest('.nocx-editor-input')
      ) {
        this._pasteMenuDispose?.()
        this._pasteMenuDispose = render(
          () =>
            createComponent(ContextMenu, {
              open: true,
              x: e.clientX,
              y: e.clientY,
              items: [
                {
                  id: 'paste',
                  icon: CopyIcon,
                  label: t('ui.confirm.paste', 'Paste'),
                  onSelect: () => {
                    if (editor.isVisible) return doPaste()
                  },
                },
              ],
              onClose: () => {
                this._pasteMenuDispose?.()
                this._pasteMenuDispose = null
              },
            }),
          document.createElement('div'),
        )
        return
      }
      const block = e.target instanceof Element ? e.target.closest<HTMLElement>('.cmd-block') : null
      if (block !== null) openBlockMenuAt(block, e.clientX, e.clientY)
    })

    // WebKitGTK pastes on release even when the press was cancelled.
    // The press below already owns this gesture, including multiline confirmation.
    target.addEventListener('mouseup', (e) => {
      if (e.button === 1) e.preventDefault()
    })
    // PRESSING THE LIVE GRID TAKES THE KEYBOARD TO THE INTENT ELEMENT
    // (nocx-zg3k3.3.1). The pane listener focuses the input that emits key
    // intent on the PRESS, not on mousedown or click: the painter's selection
    // gesture cancels `pointerdown` on a live row, which suppresses the
    // compatibility `mousedown` in WebKit, and a repaint between the press and
    // its release (the resize an operations panel opening asks for) can
    // replace the row under the pointer so the click is never dispatched. The
    // press itself is not cancelled, so it is the one event that always
    // arrives with the target still showing which surface was pressed.
    //
    // ONLY FOR THE LIVE GRID. A press on a frozen block belongs to the
    // scrollback (selection, and the editor's paste rescue, which stands
    // down when the focus is already inside the pane) — taking the keyboard
    // there would put the caret in the grid and swallow the rescue's own
    // handoff, which is what the block-paste test measures.
    target.addEventListener('pointerdown', (e: PointerEvent) => {
      const live = this.scrollback?.mountTarget ?? null
      if (e.button === 0 && live !== null && e.target instanceof Node && live.contains(e.target)) {
        this._gridPressFocusing = true
        try {
          this.takeKeyboardToGrid()
        } finally {
          this._gridPressFocusing = false
        }
      }
    })
    target.addEventListener('mousedown', (e: MouseEvent) => {
      if (e.button === 1) {
        e.preventDefault()
        void doPaste()
      }
    })

    // ── Clickable paths and urls (nocx-8yg.8) ─────────────────────────
    const scrollbackArea = this.scrollback?.scrollbackArea
    if (scrollbackArea) {
      this._installLazyRows()
      this._detachLinks = attachTerminalLinks(
        scrollbackArea,
        painterSurface,
        () => this.activeOrigin(),
        (x, y) => {
          const snapshot = this._cellModel?.current()
          const mapping = this._painter?.mapping()
          if (!snapshot || !mapping) return null
          const rect = painterSurface.getBoundingClientRect()
          const cell = mapping.pixelToCell(x - rect.left, y - rect.top)
          if (cell === null) return null
          const row = snapshot.rows[cell.row]
          if (!row) return null
          const text = row.cells.map((item) => item.grapheme).join('')
          const offset = row.cells
            .slice(0, cell.col)
            .reduce((total, item) => total + item.grapheme.length, 0)
          return {
            row: cell.row,
            text,
            offset: row.cells[cell.col]?.grapheme ? offset : Math.max(0, offset - 1),
          }
        },
        this._painter,
      )
    }

    // ── Native-mode escape (Ctrl/Cmd+Shift+.) ─────────────────────────
    target.addEventListener('keydown', (e: KeyboardEvent) => {
      const period = e.code === 'Period' || e.key === '.' || e.key === '>'
      if (period && (e.metaKey || e.ctrlKey) && e.shiftKey) {
        e.preventDefault()
        e.stopPropagation()
        this.enterNativeMode()
      }
    })

    // ── THE TARGET CHORD HAS ONE OWNER (nocx-a7mw7.6) ─────────────────
    //
    // ⌘/Ctrl+Enter means one thing — "I want the assistant" — and it is
    // recognised here and nowhere else. It used to be claimed in three
    // places, each keyed on where the browser happened to have parked the
    // focus: a capture listener on the editor's root flipped the target, a
    // capture listener on the terminal input surface summoned the editor, and a third
    // listener was added on document so a scrollback selection — which
    // releases focus onto <body>, neither of the other two — could reach
    // the flip at all. Three guard sets for one key, and between them two
    // states where the gesture did nothing: the summon was unreachable
    // from anywhere but the grid, and an open block menu swallowed the
    // chord in silence.
    //
    // IN THE CAPTURE PHASE, and that is not a style choice. The terminal
    // input surface handles keydown locally; capture at the document root
    // runs before pane input listeners and prevents the chord from becoming
    // a command intent. It also runs before
    // CM6's keymap, which binds Mod-Enter to insertBlankLine, and before
    // the editor's own root-capture listener. One position that precedes
    // all three claimants is what lets there be one claimant.
    //
    // AND IT READS THE STATE, NOT THE FOCUS. `editor.isVisible` chooses
    // between flipping and summoning — the same fact canSummonEditor's
    // first line already tests — so the gesture means the same thing from
    // the composer, from the grid, from a released selection on <body>.
    this._targetChordKeydown = (e: KeyboardEvent) => {
      if (e.key !== 'Enter' || !(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey) return
      if (!this._active || !target.isConnected) return
      // An overlay owns the keyboard while it is up (ui/overlay/stack), and
      // a text control belonging to some other surface owns its own keys.
      // Controls inside this pane are not "some other surface": the grid's
      // helper textarea is exactly where this chord is pressed from.
      if (hasOpenOverlays() || isSudoPasswordControl(e.target)) return
      const active = document.activeElement
      if (isTextEntry(active) && this._paneTarget?.contains(active) !== true) return
      // The editor's surfaces get first refusal through the ONE arbiter
      // chain, so an open recall, picker or dropdown keeps the keys it
      // already owns and this does not become a second answer to "which
      // surface has the keyboard".
      if (this.editor?.isVisible === true && this.arbitrateEditorKey(e)) return
      if (this.editor?.isVisible === true) {
        e.preventDefault()
        e.stopPropagation()
        this.toggleInputTarget()
        return
      }
      const decision = this.canSummonEditor()
      // A capture in flight and a summon already open are silent but must
      // still consume the chord so it cannot become a CR in the running
      // program while the first one finishes. The other silent states —
      // and every DOM invariant — leave the key alone.
      if (
        (decision.kind === 'silent' &&
          decision.reason !== 'summon-pending' &&
          decision.reason !== 'summon-active') ||
        decision.kind === 'invariant'
      )
        return
      // Every spoken refusal and successful summon consumes the chord
      // before capture awaits the parse fence, so it cannot become a CR in
      // the running program.
      e.preventDefault()
      e.stopPropagation()
      void this.summonEditor(decision)
    }
    document.addEventListener('keydown', this._targetChordKeydown, true)

    // ── THE COPY CHORD (nocx-1ebrs.19.1, the owner's decision of 2026-10-20)
    // ──
    //
    // Cmd+C over a VISIBLE LIVE-GRID SELECTION copies that selection and
    // clears it. With nothing selected the chord is unchanged, and CTRL+C IS
    // NOT THIS CHORD AT ALL: it keeps interrupting the running command
    // (`_globalKeydown` below) whether or not a selection is on screen,
    // which is what every other terminal does and what a person reaching
    // for a SIGINT means. The owner's decision names Cmd+C and only Cmd+C
    // (nocx-1ebrs.19.1), and the split is the platform's: one chord copies,
    // the other signals.
    //
    // WHY IT MUST BE HERE, IN CAPTURE. The owner it has to answer BEFORE is
    // the program's input: the grid's own input element turns every keydown
    // it receives into a session intent, with no notion of what is selected
    // (intent-input.ts reads keys, not the painter's state), so the chord
    // must be taken ahead of it or it is not a copy at all. A capture
    // listener on the document is exactly the position the target chord
    // already takes for the same reason, and it is the pane — not the
    // gesture — that can answer "is this keystroke mine", which is why the
    // claim lives here and the selection state stays in the gesture.
    //
    // The choice is the owner's and stated in nocx-1ebrs.19.1: a person who
    // has selected text and pressed the copy chord asked for a copy, not to
    // stop what is running. The text is already on the clipboard from the
    // release (copy-on-select, docs/vision.md:113); the chord writes the
    // same value again and takes the highlight away, which is the whole of
    // what it adds — a second way to ask, never a second copy path.
    this._copyChordKeydown = (e: KeyboardEvent) => {
      if (!e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return
      if (e.key.toLowerCase() !== 'c') return
      if (!this._active || !target.isConnected || isSudoPasswordControl(e.target)) return
      // Somebody else's text control (or an overlay) owns its own copy; the
      // grid's input element is not somebody else's — it is this pane's, and
      // it is exactly where this chord is pressed from.
      if (hasOpenOverlays()) return
      const active = document.activeElement
      if (isTextEntry(active, this.scrollback?.terminalLiveContainer)) return
      if (this.editor?.isVisible === true && active !== null && this.editor.rootContains(active))
        return
      // ONE CALL, ONE DECISION (AD-8): the gesture owns the selection, so it
      // both answers "is one on screen" and copies it. Asking and then
      // copying would be two reads of one state with a frame in between.
      // False means nothing is selected, and every other meaning of the
      // chord is left exactly as it was.
      if (this._selectionGesture?.copyChord() !== true) return
      e.preventDefault()
      e.stopPropagation()
    }
    document.addEventListener('keydown', this._copyChordKeydown, true)

    this.grantController = new GrantController({
      chip: editor.root.querySelector<HTMLButtonElement>('[data-control="grant"]') ?? undefined,
      onChange: (blocks) => {
        this.grantedBlocks = [...blocks]
      },
    })
    const chipRow = editor.root.querySelector<HTMLElement>('.nocx-editor-controls')
    if (chipRow) this.grantController.mount(chipRow)
    editor.onGrantChipClick(() => this.grantController?.toggle())
    this.grantController.setBlocks(this.grantedBlocks)
    this.markAffordance = createMarkAffordance((grant) => {
      this.ensureGrant(grant)
      this.markAffordance?.hide()
    })
    this.reconcileGrantPresentation()
    document.addEventListener('selectionchange', this.onSelectionChange)
    document.addEventListener('pointerdown', this.onSelectionPointerDown, true)
    document.addEventListener('pointerup', this.onSelectionPointerUp, true)
    document.addEventListener('pointercancel', this.onSelectionPointerUp, true)
    document.addEventListener('mouseup', this.onSelectionMouseUp)
    this._mounted = true
    this._readyResolve(true)
    log.info('nocx: terminal content ready', {
      sid: this.session?.sessionId ?? '',
    })

    // THE OTHER HALF OF THE SHOW/MOUNT PAIR (nocx-8won8). Drawing the past
    // needs two things — somebody looking at the pane, and a scrollback to
    // draw into — and either can arrive last. setVisible covers the case
    // where the show is last; this covers the case where the MOUNT is, and
    // that is the case a restored pane always takes: the activation seam
    // runs between Pane.start() and the renderer being built, so the one
    // show a restored tab ever gets finds no scrollback, and the tab then
    // stays active, so no second show comes and a page load is not a
    // reconnect. The read was never issued at all — not refused, not empty.
    // The store had both blocks under the right pane ids the whole time.
    if (this._active) void this.restorePast()

    // B.5: replay the latest viewport after async mount completes.
    // The presentation layer delivers viewports via viewportChanged;
    // if one was buffered during mount, apply it now through the
    // renderer's fitViewport path.
    if (this._latestViewport) {
      this.viewportChanged(this._latestViewport)
    }
  }

  /** State a failed start as ONE kit surface (nocx-61bl1).
   *
   *  The failure used to be a `<pre class="pane-error">` — a second
   *  vocabulary for a condition every other surface states with a
   *  StatusCard, and one that offered the person nothing to do. The card is
   *  the kit's danger band above whatever the pane already holds, and the
   *  actions are the two moves that exist: open the saved connection's
   *  editor when this pane was opened from one, and try again.
   *
   *  THE HEAD IS COVERED WHILE THE CARD IS UP. Both draw the same failure,
   *  and a pane that says it twice — once in a red band and once in a red
   *  line under it — reads as two problems. One failure, one surface — AS
   *  LONG AS THE CARD IS THE SURFACE THAT CAN ANSWER IT, which is what
   *  `_reconcileHeadCover` decides and keeps deciding (nocx-54a3c). */
  private _showStartError(err: unknown): void {
    if (this._disposed || this._paneTarget === null) return
    // THE HEAD ALREADY STATES THIS REFUSAL, and it is the surface that can
    // answer it (nocx-61bl1). A refusal that leaves a plain offer — a changed
    // host key above all — is published as `failed` before the open rejects,
    // so the head names the cause and offers `Open with plain ssh`. The open
    // that follows the key dialog's Cancel fails for that same reason, and
    // covering the head to make room for the card hid the one button that
    // continues the connection (e2e/ssh-foundation.spec.ts, C14). One
    // refusal, one surface — and it is the surface carrying the action.
    if (this._connectionHead !== null && this._connectionStore.plainOffer() !== null) {
      // THE HEAD NAMES THE CAUSE; THE BACKEND'S SENTENCE SAYS WHAT WAS TRIED
      // (ALX-3630). The head's line is a fixed phrase per cause — "the server
      // rejected the sign-in" — and the card stays out of the way of the
      // action it would cover. Dropping the message with the card left the
      // owner with two identical lines and no way to tell a Vault secret
      // holding another account's key from a broken client, which is exactly
      // the question a refused sign-in has to answer. So the backend's own
      // sentence — the credential, the account, what to check, and the one
      // action that continues — is said once, above the pane, and the head
      // keeps the button.
      this._sayRefusalAsToast(err instanceof Error ? err.message : String(err))
      this._readyResolve(false)
      return
    }
    // THE PAUSE IS THIS ERROR'S OWN FACT, not the pane's last one (review
    // finding on a4cf3e649). `restoredOpenCancelled` reads `_startFailure`, and
    // this method WRITES it — so asking the getter here read the previous
    // failure: a cancelled wait stated an empty description on its own card,
    // and a retry that failed for a real reason was overwritten with the
    // pause's sentence because the getter still held the cancelled wait.
    const paused = err instanceof LocalNetworkWaitCancelled
    let message = err instanceof Error ? err.message : String(err)
    if (paused) {
      message = t('pane.localNetworkResume', 'Retry when you are ready to reconnect.')
    } else if (isLocalNetworkUnreachable(err)) {
      message = t(
        'pane.localNetworkUnreachable',
        'Check that the host is online and that nocx has access in System Settings → Privacy & Security → Local Network.',
      )
    }
    // THE CARD IS THE ONLY SURFACE HERE, SO ITS SENTENCE IS WHAT A LATE OFFER
    // HAS TO CARRY WITH IT (nocx-54a3c): `_yieldRefusalToTheHead` moves this
    // exact string to the toast, not the raw error, because the two differ for
    // a paused Local Network restore.
    this._startFailure = { error: err, shown: message }
    if (this._paneErrorCard === null) this._paneErrorCard = mountPaneErrorCard(this._paneTarget)
    const profileId = this.sshOpts?.profileId ?? ''
    const openSettings = this.hooks.onOpenHostSettings
    this._paneErrorCard.show(
      message,
      {
        // Only a pane opened from a saved connection has a record whose
        // credentials or options can be edited; an ad-hoc host has none, and
        // a button that opened an empty editor would be a lie.
        ...(profileId !== '' && openSettings !== undefined
          ? { editConnection: () => openSettings(profileId) }
          : {}),
        retry: () => void this.retryStart(),
      },
      paused,
    )
    this._startErrorCardUp = true
    this._reconcileHeadCover()
    this._readyResolve(false)
  }

  /** The card's Retry: the same open again, in the mode for a pane that never
   *  held a session. `recover` is exactly that — it leaves the pane as it was
   *  if the retry is abandoned, instead of taking it down as a first bind
   *  would (design §5.4). */
  private async retryStart(): Promise<void> {
    const signal = this.mountAbortController?.signal
    if (this._disposed || this._retryingStart || signal === undefined || signal.aborted) return
    this._retryingStart = true
    this._paneErrorCard?.hide()
    this._startErrorCardUp = false
    this._reconcileHeadCover()
    this._connectionStore.beginOpen()
    try {
      const outcome = await this._bindSession(signal, 'recover')
      if (outcome !== 'bound') {
        this._restoreStartError()
        return
      }
      // THE SAME POST-BIND WIRING THE FIRST MOUNT TAKES (nocx-61bl1). A
      // recovered pane is an ordinary pane from here on: the click on its
      // grid, its chords, its block menu and its scrollback links are not a
      // privilege of having bound on the first attempt.
      this._settleStartErrorOnBind()
      log.info('nocx: terminal content ready after a retry', {
        sid: this.session?.sessionId ?? '',
      })
    } catch (err) {
      if (this._disposed) return
      // The vault is locked, not the host: the Unlock dialog answers this one,
      // and a card offering Retry over a locked vault asks a question the
      // person cannot answer here (nocx-61bl1).
      if (this._isVaultSealed(err)) {
        this.hooks.onVaultSealed?.()
        this._readyResolve(false)
        return
      }
      // A CANCELLED RETRY IS NOT A NEW FAILURE (ADR-8eej3e66 §8). `recover`
      // is the one mode that hands the AbortError back to its caller, so the
      // person's Cancel lands here: the pane is exactly as it was, and it gets
      // the refusal it had rather than a red card naming an abort.
      if (err instanceof Error && err.name === 'AbortError') {
        this._restoreStartError()
        return
      }
      this._showStartError(err)
      if (!this.restoredOpenCancelled) {
        log.error('nocx: the terminal retry failed', { error: String(err) })
      }
    } finally {
      this._retryingStart = false
    }
  }

  /** Hide the head's line while the start-error card states the same failure.
   *  The attribute rather than `hidden`: the head's own `display: flex` is an
   *  author rule and beats the user agent's `[hidden]` (the reason
   *  command-block-frame.css carries the variance). */
  /** Put the start failure back after a retry that bound nothing.
   *
   *  The retry hides the card before it asks, so an attempt that is cancelled
   *  (ADR-8eej3e66 §8: a person's Cancel is an end, not a failure) or that the
   *  bind abandons would otherwise leave the pane with no card, no session and
   *  no words. What goes back up is the failure the pane already had — a retry
   *  that produced no new refusal has no new sentence to say. */
  private _restoreStartError(): void {
    if (this._startFailure === null) return
    this._showStartError(this._startFailure.error)
  }

  /** Whether a refusal is the vault being locked: that one is answered with
   *  the Unlock dialog, never with a card that offers Retry (nocx-61bl1). */
  private _isVaultSealed(err: unknown): boolean {
    if (!(err instanceof RpcError)) return false
    const data = err.data as { reason?: string } | undefined
    return data?.reason === 'vault-sealed'
  }

  private _setConnectionHeadCovered(covered: boolean): void {
    const head = this._connectionHead?.element
    if (head === undefined) return
    if (covered) head.dataset.covered = 'true'
    else delete head.dataset.covered
  }

  /** Whether the start-error card may hold the head back — asked again on
   *  every observation, because the two arrive in either order (nocx-54a3c).
   *
   *  THE HEAD IS THE ONLY SURFACE THAT CAN CONTINUE (ALX-3630, C15). The card
   *  owns the backend's sentence about the credential and the two moves it
   *  came with — edit the saved connection, try again — and it knows nothing
   *  about `Open with plain ssh`, which the head draws from the backend's own
   *  offer. ONE REFUSAL, ONE SURFACE, AND IT IS THE ONE WITH THE ACTION: the
   *  card's sentence moves to the toast and the head keeps the button, in either
   *  order the socket delivers them (`_yieldRefusalToTheHead`).
   *
   *  The decision used to be taken once, at the refusal, and the transport says
   *  why that is wrong in its own words (`ws_session_handlers.go`): the
   *  response queue can overtake `pane.connection`. When the refusal arrived
   *  first there was no offer to see, the card mounted and covered the head for
   *  the rest of the pane's life, and the head went on stating `failed` with the
   *  button inside it behind `display: none` — e2e/ssh-foundation.spec.ts C15
   *  read that as `element(s) not found` on a button the product believed it had
   *  drawn. So the cover is a derivation from the store, not a snapshot of it:
   *  reconcealed only while the card is up AND the head has nothing to offer. */
  private _reconcileHeadCover(): void {
    this._setConnectionHeadCovered(
      this._waitingCardUp ||
        (this._startErrorCardUp && this._connectionStore.plainOffer() === null),
    )
  }

  /** The backend's own sentence about a refusal, said above the pane rather
   *  than in a card (ALX-3630). One spelling for both orders, so a person
   *  cannot tell from the words which one the socket happened to deliver. */
  private _sayRefusalAsToast(message: string): void {
    showToast({ level: 'danger', message })
  }

  /** ONE REFUSAL, ONE SURFACE — whichever order the socket delivers it in
   *  (ALX-3630; the coordinator's decision of 2026-12-12 on nocx-54a3c).
   *
   *  The earlier rule was applied once, at the refusal: with nothing offered yet
   *  the card mounted, and the offer that arrived afterwards left the pane
   *  saying one failure twice — a red band and a red head — or, before the
   *  cover was a derivation, a covered head with the action inside it.
   *
   *  THE SURFACE THAT FALLS IS THE ONE WITHOUT THE ACTION. A late offer takes
   *  the card down and the card's own sentence — credential, account, what to
   *  check, the advice about plain ssh — moves to the danger toast verbatim,
   *  which is exactly what the reverse order (`_showStartError`'s early return)
   *  already does. A pane with nothing to offer keeps the card, and then it is
   *  the only surface that states the failure: nothing is hidden to make a test
   *  pass, only to stop two red surfaces describing one refusal. */
  private _yieldRefusalToTheHead(): void {
    if (!this._startErrorCardUp) return
    // WITH NO HEAD THERE IS NO SURFACE TO SPEAK, so the card keeps its place —
    // the same precondition `_showStartError` checks before choosing the head.
    if (this._connectionHead === null) return
    if (this._connectionStore.plainOffer() === null) return
    const failure = this._startFailure
    this._startErrorCardUp = false
    this._startFailure = null
    this._paneErrorCard?.hide()
    if (failure !== null) this._sayRefusalAsToast(failure.shown)
    this._reconcileHeadCover()
  }

  /** A bound session ends the start failure, and with it the card and its cover
   *  (nocx-54a3c).
   *
   *  Retry cleared both before its own bind; `Open with plain ssh` binds through
   *  `_adoptReplacement` and cleared neither, so a pane that recovered from a
   *  refused Vault password kept a red "this terminal did not start" band over a
   *  working shell — and, because the store's plain offer disappears the moment
   *  the transport leaves `failed`, the reconciliation then re-covered the head
   *  and hid the connection state of a live terminal for the rest of its life. */
  private _settleStartErrorOnBind(): void {
    this._paneErrorCard?.hide()
    this._startErrorCardUp = false
    this._startFailure = null
    this._reconcileHeadCover()
    this._completeMount()
  }

  /**
   * The head's one action: register the reconnect with the backend.
   *
   * ONE CALL AND NOTHING RELEASED HERE (review finding C). The backend
   * validates the epoch and closes the old shell as part of the action; a
   * renderer that closed first could kill a shell whose reconnect the backend
   * then refuses. The divider and the new binding wait for the replacement
   * session on pane.opened, which is also the path an automatic reconnect
   * takes.
   */
  private async reconnectFromHead(): Promise<boolean> {
    if (this._disposed) return false
    if (this._connectionStore.restartEnded()) {
      // A local pane has no connection observations to drive a persistent
      // head after reopening. Its temporary ended-session offer is over.
      if (this.sshOpts === undefined) {
        this._connectionHead?.dispose()
        this._connectionHead = null
      }
      this._connectionStore.beginOpen()
      this.scrollback?.blockManager.markReconnected()
      try {
        return (await this._bindSession(new AbortController().signal, 'rebind')) === 'bound'
      } catch (err) {
        showToast({ level: 'danger', message: String(err) })
        log.warn('nocx: opening the ended pane again failed', {
          pane: this.pane.paneId,
          error: String(err),
        })
        return false
      }
    }
    let offer = this._connectionStore.offer()
    if (offer === null) return false
    const confirmation = this._connectionStore.offerForConfirmation()
    if (confirmation !== null) {
      if (
        !(await this._askBeforeThePressEndsShells(
          confirmation.offer.endsShells,
          confirmation.switchesToBlocks,
        ))
      ) {
        this._connectionHead?.releasePress()
        return false
      }
      if (this._disposed) return false

      const standing = this._connectionStore.confirmedOffer(confirmation)
      if (standing === null) {
        this._connectionHead?.releasePress()
        showToast({
          level: 'warning',
          message: t(
            'connection.confirmationChanged',
            'The connection changed while you were confirming. Review the action and try again.',
          ),
        })
        return false
      }
      offer = standing
    }
    try {
      const transport = this._connectionStore.current()?.observation.transport
      if (transport?.state === 'failed' && transport.cause === 'no-channel') {
        this._connectionHead?.note(null)
      }
      await this._connectionClient.reconnectPane(this.pane.paneId, offer.connectionEpoch)
      return true
    } catch (err) {
      // A confirmed press can be refused before the backend publishes another
      // observation, for example if a newer epoch is already in flight.
      if (confirmation !== null && !this._disposed) {
        this._connectionHead?.releasePress()
        showToast({
          level: 'warning',
          message: t(
            'connection.confirmationFailed',
            'The connection action could not be confirmed. Check the pane before trying again.',
          ),
        })
      }
      log.warn('nocx: the reconnect was not registered', {
        pane: this.pane.paneId,
        error: err instanceof Error ? err.message : String(err),
      })
      return false
    }
  }

  private async openPlainFromHead(paneId: string, epoch: number): Promise<void> {
    if (this._disposed) return
    if (this._typedSSHPlainAction !== null) {
      this._typedSSHPlainAction()
      return
    }
    if (this._typedSSHOpening !== null && this._typedSSH === null) {
      // The failed observation can reach the head before the open refusal.
      this._typedSSHPlainPressed = true
      return
    }
    try {
      this._connectionHead?.note(null)
      await this._connectionClient.reconnectPane(paneId, epoch, 'open-plain')
    } catch (err) {
      const offer = this._connectionStore.plainOffer()
      if (offer?.connectionEpoch === epoch) {
        this._connectionHead?.note(err instanceof Error ? err.message : String(err))
        this._connectionHead?.releasePress()
      } else {
        showToast({ level: 'danger', message: err instanceof Error ? err.message : String(err) })
      }
    }
  }

  /**
   * The one question a Reconnect press may have to ask (design §5.4).
   *
   * A press that would end plain shells takes their work with it, so the number
   * is said BEFORE the press — unless the head's own line has already named it,
   * which is what a stopped or stalled connection does (connection-store's
   * `offerAsksFirst`). `endsShells: 0` ends nothing and is never a question.
   */
  private _askBeforeThePressEndsShells(endsShells: number, switching: boolean): Promise<boolean> {
    // THE PRESS THAT TAKES A PROVED SHELL IS NOT A RECONNECT (design §5.2,
    // nocx-oalo1.8.4): the connection is working, and what ends is the plain
    // shell the person typed into. The question names what the button names.
    return showConfirm(
      switching
        ? t('connection.switchConfirm', 'Switch to blocks and end {n} shell(s)?', {
            n: endsShells,
          })
        : t('connection.reconnectConfirm', 'Reconnect and end {n} shell(s) on this connection?', {
            n: endsShells,
          }),
      confirmLabels(
        switching
          ? t('connection.switchToBlocks', 'Switch to blocks')
          : t('connection.reconnect', 'Reconnect'),
        t('connection.cancel', 'Cancel'),
      ),
    )
  }

  /**
   * The head's press, for a caller that holds the pane rather than the screen
   * (a test, an embedding). It refuses exactly as the button does: no offer
   * from the backend, no press. The renderer decides nothing here — it asks
   * the owner and adopts the answer.
   */
  async pressReconnect(): Promise<boolean> {
    return this.reconnectFromHead()
  }

  /**
   * Stop listening as the OLD session. It is not closed and its handle is not
   * released (review finding C): the backend owns when a shell ends, and the
   * replacement is adopted from pane.opened. What must stop are the
   * subscriptions on the shared dispatcher, which would otherwise deliver a
   * dead session's facts into the new pane, and the seam readers keyed by a
   * session id that will never paint again.
   */
  private _detachSessionWiring(): void {
    this.sudoCard?.cancel()
    this.env?.detach()
    this.env = null
    this._lifecycleUnsub?.()
    this._lifecycleUnsub = null
    this._historyRecordedUnsub?.()
    this._historyRecordedUnsub = null
    this._integrationUnsub?.()
    this._integrationUnsub = null
    this._signalUndeliveredUnsub?.()
    this._signalUndeliveredUnsub = null
    this._toolSurfaceUnsub?.()
    this._toolSurfaceUnsub = null
    this._dropToolSurfaceNotice()
    this._toolSurface = null
    this._publishFailureUnsub?.()
    this._publishFailureUnsub = null
    this._dropPublishNotice()
    this._publishNoticeDismissed = false
    if (this._boundSessionId !== null) {
      paneScreenReaders.delete(this._boundSessionId)
      paneScreenMappings.delete(this._boundSessionId)
    }
    this._recoveryAcking = false
    this._recoveryAckClaim = null
    this._projections?.reset()
    this.lifecycle.reset()
    this._recovery = null
  }

  /**
   * Give this pane a live backend session, and wire everything that hangs off
   * one.
   *
   * IT RUNS MORE THAN ONCE. It used to be the middle of mount(), which runs
   * exactly once per pane by construction (panes.ts: Pane.start is
   * mount-once), and that is why a lost session was terminal: the only owner
   * of "this pane must have a session" could never be asked again. Everything
   * ABOVE the extraction point — the renderer, the editor, the scrollback, the
   * DOM listeners, the pane's own chrome — belongs to the PANE and is built
   * once; everything here belongs to the SESSION and is rebuilt with it.
   *
   * The line between the two is the whole correctness of a reconnect, and it
   * is drawn by what a thing OUTLIVES: the scrollback outlives the session (it
   * is the work), the lifecycle kernel does not (it describes a shell that no
   * longer exists).
   *
   * `mode` says which call this is. It changes what an ABORT does, and the
   * difference matters: a first bind that is abandoned takes the pane down, a
   * rebind that is abandoned must leave the pane as it was, holding the
   * scrollback the person did not want to lose. A RECOVERY bind is the same
   * leaving-alone applied to a pane that never held a session; it draws no
   * reconnection divider because no connection ended here.
   *
   * Returns 'bound' when a session is attached, 'uncertain' when the backend
   * could not say whether this pane's session exists (the pane keeps its
   * surface and its card), 'no-channel' when an SSH open needs Reconnect, and
   * 'aborted' when the mount signal ended the call.
   */
  private async _bindSession(
    signal: AbortSignal,
    mode: 'first' | 'rebind' | 'recover',
    /** The open result already registered by the client. */
    preset?: SessionHandle,
    /** True when pane.opened re-attached the same running shell (newShell: false). */
    takenBack = false,
  ): Promise<'bound' | 'uncertain' | 'no-channel' | 'aborted'> {
    // A RE-ATTACHED SHELL NEVER EXITED (nocx-oalo1.7.2, design §5.4): it is
    // still standing in the verified directory it last reported via OSC 7, and
    // because it is already at its prompt no fresh OSC 7 arrives on reattach.
    // Carry that verified cwd and title across the rebind; a replacement shell
    // (takenBack === false) still starts unverified per AD-5.
    const carriedEnv =
      takenBack &&
      preset !== undefined &&
      this.session?.sessionId === preset.sessionId &&
      this._cwdVerified &&
      this._cwd !== ''
        ? { cwd: this._cwd, cwdVerified: true, programTitle: this.programTitle }
        : null
    // Bumped for every bind, including this one: the recovery-ack claim
    // further below (_recoveryAckClaim) reads this._bindGeneration directly
    // to tell its own bind apart from a later one. Advancing it here has no
    // local reader any more — the establishment-acknowledgement closures
    // that used to capture it were removed with the mechanism (ADR-0062).
    // A NEW BIND IS A NEW OBJECT (review round 9). Everything the submit path
    // keeps per session — the held queue, the held raw window, the integration
    // verdict and the startup flags read beside it, the pending attempts, the
    // queued intents, the release chain — lives in BindState, and this call
    // REPLACES it. Nothing a previous session left can be read, released or
    // delivered by this one: the new object starts `opening`, with an UNKNOWN
    // verdict, and the old object is unreachable. (Rounds 5 and 7 each reset a
    // field here; the object is why there is nothing left to remember.)
    this._detachSessionWiring()
    this._sessionExited = false
    this._discardQueuedIntents()
    // A LINE HELD FOR THE BIND THIS CALL REPLACES GOES BACK TO THE PERSON NOW
    // (ALX-2189; review round 4). The replacement drops the old object's
    // `held` queue with it, and a quiet swap rebinds this way with no fact
    // between the submit and the bind — an integrated shell that was proved
    // before the bind replaced the plain one, so nothing ever settles the old
    // bind. Settling first runs the one owner of "give the held lines back"
    // against the object that holds them; carrying them into the new object,
    // or writing them into the session that replaced it, is exactly what
    // round 4 forbids. This call site is the one owner of the replacement
    // (AD-8), which is why the settle belongs here and not in the swap.
    this._settleDeferredShellSubmissions()
    if (this._target) this.hooks.onStepSourceRemoved?.([this._target])
    this._bind.panels.abort()
    this._bind = new BindState(this._bind.generation + 1)
    // AND THE EDITOR'S OWN PER-SUBMIT STATE (review round 10, P2): a reference
    // resolution still pending from the lost session left `_submitInFlight`
    // true, so the replacement's first Enter was vetoed and nothing retried it.
    // The token the editor holds for a submit is per bind; the new bind starts
    // with none.
    this.editor?.resetSubmitInFlight()
    // AND THE HELD ROWS COME BACK, BECAUSE THE SCREEN THEY WERE HELD FOR IS
    // OVER (nocx-djx1u). The running block's body holds
    // the rows its painted screen has not passed yet, and the count is only
    // meaningful on the generation that produced it: this bind ends that
    // generation here, and the body takes every row the record holds rather
    // than waiting for a frame from a screen that is gone. The generation
    // itself is what keeps a later delivery from re-taking the hold
    // (`_rowsTheScreenPassed`), so nothing here has to be remembered as a
    // released flag (e2e/connection-overlay.spec.ts).
    this._screenGeneration++
    this.scrollback?.blockManager.setStepOutputFrame(null, this._screenGeneration)
    this.scrollback?.blockManager.releaseHeldRows()
    // AND THE FRAME THE PREVIOUS BIND LEFT WAITING. It describes a screen this
    // pane no longer shows, and a paint of it would be measured against a row
    // space the new session does not share (see the stored-rows hold below).
    this._pendingPaint = null
    // Both coordinates belong to the old session. A replacement can reach
    // the same revision before its first frame has painted.
    this._lastPaintedRevision = undefined
    this._lastPaintedBaseRow = undefined
    this._releaseHiddenFrames()
    if (this._paintFrameHandle !== 0) {
      cancelAnimationFrame(this._paintFrameHandle)
      this._paintFrameHandle = 0
    }
    for (const unsubscribe of this._blockRowsUnsubs) unsubscribe()
    this._blockRowsUnsubs = []
    this._blockRowsInFlight.clear()
    this._blockRowsRefreshPending.clear()
    this._blockRowsFinalPending.clear()
    this._blockRowsPagePending.clear()
    // The pane's own parts, which this method uses and never creates. A caller
    // that has not built them is a programming error rather than a state to
    // handle: mount() builds them before the first bind, and a rebind only
    // ever runs on a pane that mounted.
    const target = this._paneTarget
    const host = this.host
    if (target === null || host === null || this.editor === null || this.scrollback === null) {
      return this._finishBind('aborted')
    }
    const editor = this.editor
    const scrollback = this.scrollback
    const lifecycleBind = this._bind
    const lifecycleSubscription = new LifecycleClient(
      this.client.dispatcher,
    ).subscribeLifecycleChanged((fact) => {
      // ADR-0024 decision 8: a lost fact carrying a recovery contract
      // opens a restoration episode — the channel died while the shell
      // was reachable, and the shell will restore its visible native
      // prompt at the next prompt boundary, writing the one-shot fence.
      // From this instant until the acknowledgement lands, the session
      // is neither an authenticated terminal nor advertised as a usable
      // conventional one (the capability rail is suppressed below; the
      // editor holds no authority and offers none). A native fact ends
      // the episode.
      if (fact.lifecycle === 'lost' && fact.recovery) {
        const nextRecovery = {
          episodeId: fact.recovery.episodeId,
          sighted: fact.recovery.state === 'sighted',
        }
        if (this._recovery !== null && this._recovery.episodeId !== nextRecovery.episodeId) {
          this._recoveryAcking = false
          this._recoveryAckClaim = null
        }
        this._recovery = nextRecovery
      } else if (fact.lifecycle === 'native') {
        this._recovery = null
        this._recoveryAcking = false
        this._recoveryAckClaim = null
      }
      // The kernel applies the fact and notifies onChange on a real
      // change; the ownership sync runs there, once.
      //
      // There used to be an establishment acknowledgement here (ADR-0024
      // decision 9's old mechanism, a now-removed RPC call): the backend
      // withheld the shell's accept until this renderer sent one back for
      // the exact generation the fact carried. ADR-0062 removed it — the
      // backend now flushes the accept on its own authority as soon as it
      // is minted, because a pane the backend itself opens
      // (WSServer.OpenSession) has no subscriber to ever send this
      // acknowledgement, and such a pane could never establish. What made
      // the removal safe is nocx-ui8q6.1: a pane whose axis reads
      // `starting` shows no grid and drops keystrokes, so the window this
      // mechanism used to guard — a suppressed prompt with an editor not
      // yet ready — is now closed on the renderer's own side instead.
      const before = this.lifecycle.state
      this.lifecycle.applyFact(fact)
      // The notice is best effort. The accepted lifecycle replay also
      // carries the verdict, including a later successful manual Stop.
      const current = this.lifecycle.state
      if (current !== before && current.kind === 'running' && current.attempt.state === 'open') {
        const { id, signalDelivery } = current.attempt
        if (signalDelivery) this.scrollback?.blockManager.setStopDelivery(id, signalDelivery)
      }
      const attempt = fact.attempt
      if (
        this._bind === lifecycleBind &&
        attempt?.origin === 'app' &&
        attempt.state === 'open' &&
        attempt.submitId !== undefined
      ) {
        lifecycleBind.pendingAgentAdmissions.get(attempt.submitId)?.(attempt.id)
      }
      // A sighted lifecycle state is the reconnect-safe proof that the
      // backend runtime matched this exact episode's private nonce. Apply
      // conventional presentation synchronously before acknowledging.
      if (fact.lifecycle === 'lost' && fact.recovery?.state === 'sighted') void this._ackRecovery()
      // HELD TYPE-AHEAD WAITS FOR THE SHELL'S OWN PRESENTATION (design §5.8):
      // prompt_ready sends it to the composer, a native fact to stdin.
      this._applyTypeAhead(this._connectionCondition)
      // Said out loud, because the kernel refuses a fact in silence and the
      // only other trace is an editor that never appears: a pane whose
      // prompt_ready was dropped and one whose prompt_ready never arrived
      // look identical on screen and in every screenshot.
      log.debug('nocx: lifecycle fact', {
        sid: this.session?.sessionId,
        lane: fact.lane,
        lifecycle: fact.lifecycle,
        domain: fact.domain,
        epoch: fact.epoch,
        // WHICH ATTEMPT MOVED THE STATE, and WHEN (nocx-atpw5.1.39). A
        // `prompt_ready -> running` line without them cannot be read: a real
        // command and a replayed fact print the same three words, and the
        // order they happened in was the other half. The id is the fact's own
        // (absent on a fact that names no attempt), and `at` is the renderer's
        // clock, because the backend's line for the same fact may be missing
        // from the report entirely.
        attempt: fact.attempt?.id,
        tn: Math.round(performance.now()),
        attemptState: fact.attempt?.state,
        attemptOrigin: fact.attempt?.origin,
        at: new Date().toISOString(),
        from: before.kind,
        to: this.lifecycle.state.kind,
        applied: this.lifecycle.state !== before,
      })
    })
    const historySubscription = subscribeHistoryRecorded(this.client, (receipt) => {
      const block = this.scrollback?.blockManager.blockForAttempt(receipt.attemptId)
      this.attachRecordedAck(0, block, receipt)
      const ledgerId = this.attemptEntryIds.get(receipt.attemptId)
      if (ledgerId === undefined) {
        this.earlyHistoryReceipts.set(receipt.attemptId, receipt)
        return
      }
      this.settleStoredEntry(ledgerId, receipt.entryId)
      this.attemptEntryIds.delete(receipt.attemptId)
    })
    this._historyRecordedUnsub = historySubscription.unsubscribe
    this._lifecycleUnsub = lifecycleSubscription.unsubscribe
    const refreshBlockRows = (params: unknown): void => {
      if (typeof params !== 'object' || params === null) return
      if (!('entryId' in params) || typeof params.entryId !== 'string' || params.entryId === '')
        return
      void this._refreshBlockRows(params.entryId)
    }
    const onBlockClosed = (params: unknown): void => {
      // BlockClosed (contracts/block.closed.schema.json, nocx-2v80t.3.27):
      // the backend met the command's completion with its end marker, and
      // the block's rows are whole. It is the ONE event a finished block
      // closes on — the renderer no longer watches the stream for a fence of
      // its own (ADR-0066 moved that rendezvous beside the emulator). A kept
      // block requests a final read here. If a growth read is still running,
      // `_refreshBlockRows` queues one follow-up so a waiter receives the rows
      // the close made final. A block the store did not keep has nothing to read.
      if (typeof params !== 'object' || params === null) return
      if (!('entryId' in params) || typeof params.entryId !== 'string' || params.entryId === '')
        return
      const closed: BlockClosed = {
        entryId: params.entryId,
        kept: 'kept' in params && params.kept === true,
        screenAnchor:
          'screenAnchor' in params && isBlockScreenAnchor(params.screenAnchor)
            ? params.screenAnchor
            : null,
      }
      const close = (): void => {
        this.scrollback?.blockManager.blockClosed(closed.entryId, closed.screenAnchor)
      }
      if (closed.kept) {
        // THE RUNNING PRESENTATION STAYS UNTIL THE FINAL ROWS ARE IN HAND
        // (nocx-3wmve). The swap paints the frozen card from the rows the last
        // OPEN read returned; the sealed read is two round trips behind, so a
        // command's closing rows — which exist only in the live grid at this
        // moment — would vanish until it lands, and a reader anchored on one of
        // them had nothing to restore. Nothing is swapped until the read
        // answers; then the one held swap runs, whole.
        void this._refreshBlockRows(closed.entryId, true).then(close, close)
        return
      }
      close()
    }
    const onBlockCleared = (params: unknown): void => {
      // BlockCleared (contracts/block.cleared.schema.json, nocx-2v80t.3.17):
      // the backend sighted a real erase and this is the LIVE half of it —
      // the client no longer decides a clear from the command's text.
      if (typeof params !== 'object' || params === null || !('keepEntryId' in params)) return
      const keepEntryId = typeof params.keepEntryId === 'string' ? params.keepEntryId : null
      // The live tier's surface rendezvouses with the same fact
      // (nocx-zg3k3.10.4): ED3 erased the emulator's saved lines, so
      // nothing painted above the live rectangle survives it, and no
      // boundary row is invented. But the notification reaches EVERY
      // pane's dispatcher (one socket, one client), so the wipe is scoped
      // by the session the event names — a markerless pane beside an
      // integrated one loses nothing when the other clears.
      const clearedSession =
        'sessionId' in params && typeof params.sessionId === 'string' ? params.sessionId : null
      if (clearedSession !== null && this.session?.sessionId === clearedSession) {
        this._liveHistory?.cleared()
      }
      this.scrollback?.onClearBoundary(keepEntryId)
    }
    this._blockRowsUnsubs.push(
      this.client.dispatcher.subscribe('block.grew', refreshBlockRows),
      this.client.dispatcher.subscribe('block.closed', onBlockClosed),
      this.client.dispatcher.subscribe('block.cleared', onBlockCleared),
      this.client.onBlockOutputStart((anchor) => {
        // The row this anchor names is an absolute row of the screen the pane
        // has installed NOW — the generation travels with it, because the
        // running block's hold is only ever taken against that screen
        // (nocx-djx1u; see `_rowsTheScreenPassed`).
        this.scrollback?.blockManager.setOutputStartAnchor(
          anchor.entryId,
          anchor,
          this._screenGeneration,
        )
        // A quiet TUI may send no further frame. Place a late anchor on the
        // current snapshot even if frames coalesced past its revision:
        // acceptOutputStartFrame checks the buffer identity and subtracts
        // this snapshot's base row. Move the clip now only if those rows
        // are already painted; otherwise their pending paint owns the move.
        const snapshot = this._pendingPaint ?? this._cellModel?.current()
        const blocks = this.scrollback?.blockManager
        if (
          snapshot &&
          snapshot.revision >= anchor.screenRevision &&
          snapshot.geometry.cols === anchor.cols
        ) {
          blocks?.acceptOutputStartFrame(snapshot)
          const running = blocks?.runningBlock
          if (
            this._lastPaintedRevision === snapshot.revision &&
            running?.attemptId === anchor.entryId &&
            running.outputAnchorOffset !== undefined
          ) {
            this.scrollback?.outputAnchorLanded()
            blocks?.setStepOutputFrame(snapshot, this._screenGeneration)
          }
        }
        this.scrollback?.outputAnchorChanged()
      }),
    )
    let session: SessionHandle
    if (preset !== undefined) {
      session = preset
    } else {
      try {
        session = await this.openSessionWithHostKeyRecovery(signal)
      } catch (err) {
        // A PERSON'S CANCEL IS AN END, NOT A FAILURE (ADR-8eej3e66 §8). The
        // Operations row's Cancel withdraws the open by its request id, and
        // the dispatcher rejects the call with AbortError — the same
        // outcome this method already has for a mount nobody wants any
        // more. A first bind takes the tab with it (the person cancelled
        // the connection they asked for, so the tab they were waiting on
        // has nothing left to show), and a rebind or a recovery leaves the
        // pane exactly as it was.
        if (err instanceof Error && err.name === 'AbortError') {
          // Recovery keeps the pane, so its caller restores an actionable offer.
          if (mode === 'recover') throw err
          if (mode === 'first') {
            editor.dispose()
            scrollback.dispose()
            this._readyResolve(false)
            host.requestClose()
          }
          return this._finishBind('aborted')
        }
        // The RPC can overtake pane.connection on the socket. Its reason
        // lets the pane finish mounting while the connection head waits for
        // the backend's observation and Reconnect offer.
        if (mode === 'first' && this.sshOpts !== undefined && err instanceof RpcError) {
          const data = err.data as { reason?: string } | undefined
          if (data?.reason === 'no-channel') {
            if (signal.aborted) {
              editor.dispose()
              scrollback.dispose()
              this._readyResolve(false)
              return this._finishBind('aborted')
            }
            this._connectionHead?.note(err.message)
            return this._finishBind('no-channel')
          }
        }
        if (!(err instanceof LiveSessionUncertainError)) throw err
        // THE SHELL IS NOT PROVEN GONE, SO NO REPLACEMENT IS OPENED
        // (nocx-3an1s.1.5). This pane keeps its surface and its scrollback and
        // offers a retry that re-asks the inventory and the claim. This is not
        // the SSH connection head's replacement offer. The fallback this replaces
        // — put a second shell beside every live one on a single transient
        // failure and exhausted the helper's window budget doing it.
        log.warn('nocx: this pane\u2019s session could not be established or ruled out', {
          pane: this.pane.paneId,
          error: err.message,
        })
        this._pendingAdoption = true
        this._showInventoryOffer(err.message)
        return this._finishBind('uncertain')
      }
    }

    if (signal.aborted) {
      // A recovered handle still names the saved shell. Leaving the view
      // detaches it; only an explicit end-session disposal may end its work.
      if (mode === 'recover' && !this._disposeEndsSession) session.detach()
      else session.close()
      // A FIRST bind that is aborted takes the pane down with it: nothing
      // has been shown and there is nothing to leave behind. A REBIND that
      // is aborted must leave the pane exactly as it was — its scrollback
      // is the work the person did not want to lose, which is the whole
      // reason the tab was never closed. A RECOVERY bind is that same
      // leaving-alone: the pane mounted without a session and keeps its card.
      if (mode === 'first') {
        editor.dispose()
        scrollback.dispose()
        this._readyResolve(false)
      }
      return this._finishBind('aborted')
    }

    // The previous binding's delivery fact is not the new one's: a rebind is a
    // new session whose own publish either landed (nothing to say) or did not
    // (its own notification, on its own id). Left standing, the old card would
    // describe a copy that this open may well have made.
    this._dropPublishNotice()
    this._publishNoticeDismissed = false
    this.snapshotStore.reset()
    this.session = session
    this._syncRemoteBridgeSession()
    this._pendingAdoption = false
    this._inventoryOffer?.dispose()
    this._inventoryOffer = null
    this._boundSessionId = session.sessionId
    const sessionBind = this._bind
    const isCurrent = (): boolean =>
      this._bind === sessionBind && this.session === session && !this._disposed
    session.onAttachment((attachment) => {
      if (!isCurrent()) return
      sessionBind.attachmentRevision++
      if (attachment.kind === 'unavailable') void this._restoreIfLocalIsActive(session)
      if (attachment.kind !== 'attached') return
      session.setVisible(this._active)
      sessionBind.callHeld = false
      this._releaseDeferredShellSubmissions()
      void this.drainSessionCallQueue()
    })
    // READ THE ACK'S OWN VERDICT THE MOMENT THE SESSION NAMES IT. A store
    // observation can arrive between here and the integration subscription
    // below; with the bind's default `false` the gate would read that as a
    // raw shell and release held type-ahead before the session had a verdict.
    this._awaitsIntegration = session.awaitsIntegration
    this._bind.sessionId = session.sessionId
    this._resetFrameMetadataSession(session.sessionId, true)
    // THE LIVE TIER'S PAGE SEAM (nocx-zg3k3.10.4): the session's
    // historyPage call and its rows carrier, handed to the surface in one
    // bind. A rebind replaces both with the new session's — a new session
    // is a new history space, and the bind forgets the painted past.
    this._liveHistory?.bind(session)
    // NOTHING IS ANNOUNCED FOR THE RECLAIM (nocx-ipuy3, the owner's decision
    // of 2026-11-08). A reclaim used to raise a card above the pane stating
    // bytes the recording's size limit had dropped — a session-level number
    // that named no place a person could look at, and that a full-screen
    // program's redraws kept growing until the card returned every time it
    // was closed. The missing output a person can READ is now said where it
    // was cut, in the block's own history (scrollback/block-rows.ts): the
    // stored rows carry absolute row numbers, so the hole between two kept
    // rows is the place, and the line at it is the whole statement. Nothing
    // arrives here for a live gap either: the byte cursor and its
    // acknowledgement are the ipc layer's, and a loss with no readable rows
    // behind it — a full-screen program's redraws above all — has nothing
    // to say in a scrollback.
    session.onProtocolError((message) => {
      if (isCurrent()) showToast({ level: 'danger', message })
    })
    historySubscription.bindSession(session.sessionId)
    lifecycleSubscription.bindSession(session.sessionId)
    // THE PANE IS THE DROP TARGET, and this is where it can say so: the
    // session is what the drop has to be routed to, and it does not exist
    // until now. Wails' runtime looks for the nearest ancestor carrying
    // data-file-drop-target and hands Go every attribute of that element,
    // so data-session-id is how a native drop knows which tab it landed
    // on. Nothing here reads a file and nothing here names a destination
    // — Go mints source tickets (design R2) and the renderer then calls
    // files.upload with its own bindingId.
    //
    // In a browser (dev-web) these attributes cost nothing and mean
    // nothing: there is no Wails runtime to read them, and a drop yields
    // File objects the renderer streams itself.
    this.markAsFileDropTarget(session.sessionId)
    // …and this is where it starts LISTENING. Both halves of the gesture
    // are attached here: the DOM drop (a browser, where the renderer gets
    // File objects) and the files.dropped notification (the Wails window,
    // where the drop went to Go and came back as source tickets). The
    // module decides which half is live; this decides only that the pane
    // has one, and that it stops when the pane does.
    this.attachDrop(target)
    // The workspace is READ here, not assumed: the renderer named a pane
    // and the backend walked pane -> tab -> workspace itself, so this is
    // where a session's placement is learnt at all. It is recorded as
    // provenance and drives nothing — §5.5 forbids any surface before the
    // fence epic from acting on membership.
    log.info('nocx: session opened', {
      sid: session.sessionId,
      cwd: session.cwd || '',
      workspace: session.workspaceId,
    })

    // The open ack carries the resolved launch policy and the refusal
    // reason (nocx-4t37.2): the capability control starts from the
    // backend's own resolution, never from a second fetch that could
    // disagree with it.
    this._policy = session.integrationMode ?? 'auto'
    // awaitsIntegration rides the session handle regardless of which ack
    // produced it — the open ack (nocx-ui8q6.6) for a session this pane
    // opened, the attach ack (nocx-ty0hc) for one it reclaimed or reattached
    // to — and it is read and acted on HERE, before the subscription below
    // and before anything has a chance to paint — this is what closes the gap
    // nocx-ui8q6.1 left open: without it, `_integration` is null until the
    // first fact and isAwaitingIntegration read that null as "conventional by
    // design" even for a session the ack already said would start
    // `starting`. Calling _syncPaneWaiting synchronously, in the same
    // tick as the ack, means a session that IS about to start `starting`
    // never has a frame in which its grid is live before its axis has
    // answered — the fact just arrives a moment later on the subscription
    // installed next.
    this._awaitsIntegration = session.awaitsIntegration
    this._enteredIntegrationStartup = session.awaitsIntegration
    this._syncPaneWaiting()
    this._syncLifecycleOwnership()
    // The integration axis is a SUBSCRIPTION, not a field of the ack: the
    // backend revises it as it learns (starting → integrated, or →
    // conventional with a reason, or → lost). Subscribed before anything
    // else touches the session so the first status — which the server
    // sends immediately after the ack — cannot arrive unheard.
    // The held Stop's settlement is a SUBSCRIPTION for the same reason the
    // integration axis is: it is an event that may never come (a Stop that
    // lands says nothing) and the renderer has to be listening before it can.
    // Subscribed beside the integration axis, before anything else touches the
    // session, so a notice cannot be raised into a pane that is not listening.
    this._signalUndeliveredUnsub = subscribeSignalUndelivered(this.client.dispatcher, (fact) => {
      if (fact.sessionId !== session.sessionId) return
      this._applySignalUndelivered(fact)
    })
    this._integrationUnsub = subscribeIntegrationChanged(session, (fact) => {
      if (fact.sessionId !== session.sessionId) return
      this._applyIntegration(fact)
    })
    this._toolSurfaceUnsub = subscribeToolSurfaceChanged(this.client.dispatcher, (fact) => {
      if (fact.sessionId !== session.sessionId) return
      this._applyToolSurface(fact)
    })
    // The bundle's delivery outcome, subscribed here for the same reason: the
    // backend settles it while the open is being answered and replays it on
    // attach, so the listener has to exist before the attach reply lands
    // (nocx-1kejz.4).
    this._publishFailureUnsub = subscribePublishFailed(this.client.dispatcher, (fact) => {
      if (fact.sessionId !== session.sessionId) return
      this._applyPublishFailure(fact)
    })
    // The statement is OBSERVED: until the first marker arrives, an auto
    // session honestly reads "Native input" — the launcher may be
    // mid-start, and the first prompt flips it to command blocks.
    this._updateCapability()
    // The domain-scoped environment projection (bead nocx-u7uh.11):
    // cwd, host, the tab title and the completion scope follow the ACTIVE
    // domain. The lane tier is seeded from the session-open facts — the
    // provider's cwd guess (unverified, AD-5) and the ssh binding — and
    // the root domain inherits them at establishment, so integration
    // takes over seamlessly. A fresh CHILD domain starts blank and is
    // populated by its own reports, exactly as the parent was.
    this.env = new DomainEnvironmentProjection(this.lifecycle, () => this._applyEnvironmentView())
    this.env.seedLane({
      cwd: carriedEnv?.cwd ?? (session.cwd || ''),
      cwdVerified: carriedEnv?.cwdVerified ?? false,
      host: this.sshOpts?.host ?? this._typedSSH?.host ?? '',
      user: this.sshOpts?.user ?? this._typedSSH?.user ?? '',
      isLocal: this.sshOpts === undefined && this._typedSSH === null,
      // '' — not the host. This field is the PROGRAM's own OSC 0/2 title, and
      // it used to be seeded with the host as a stand-in for "the tab has a
      // name"; the tab now names itself (`connectionTitle` below), so the
      // stand-in only made a stale address outrank the connection's name
      // (nocx-ouru5.1.2).
      programTitle: carriedEnv?.programTitle ?? '',
    })
    this.env.attach()

    // The SHARED half of command discovery (carrier design §8). The
    // backend validates and delivers the session-local shell names in a
    // typed commandSnapshot effect; aliases, builtins, keywords and
    // functions belong to this shell and to no other. The target's PATH set is the opposite: the
    // same for every tab open on this target, and thousands of directory
    // reads to enumerate. So it is asked ONCE here, and the backend serves
    // ten tabs to one host from a single scan invalidated on the mtime of
    // each PATH directory.
    //
    // Fired and not awaited: a session must come up whether or not a
    // remote host answers, and the store starts in `running`, which is
    // exactly what the dropdown says while this is outstanding.
    void this.fetchCommandNames(session.sessionId, this.snapshotStore)
    // The origin answer changed from null to a live session: an
    // already-active tab whose session (re)opens must push the change
    // without a tab switch, the same as a cwd or an environment change.
    // _applyEnvironmentView fires it after every field activeOrigin()
    // reads is initialised (the projection's first reconcile applies the
    // lane seed above).
    this._applyEnvironmentView()

    // Signal adoptability for alias tabs (no saved profile yet).
    // Must come after the session opens so adoption is only offered
    // to sessions that actually connected — a failed connect never
    // reaches this point (it throws to the outer catch).
    if (this.sshOpts && !this.sshOpts.profileId) {
      this.hooks.onAdoptabilityChange?.(true)
    }
    this.pushTitle()

    // Nothing else will say the opening ended on a session that draws no
    // prompt marker — see SETTLE_BACKSTOP_MS.
    this._settleTimer = window.setTimeout(() => this._settle(), SETTLE_BACKSTOP_MS)

    // THE PANE'S CELL MODEL (nocx-zg3k3.2.8). One per pane, created here —
    // the bind is where a pane gains the session whose screen the frames
    // describe, and every attach is owed a baseline full snapshot, so a
    // fresh model misses nothing and a backend restart's revision reset
    // needs no special case. The reader joins the test seam under the
    // session id the pane publishes; the painter reads the accepted model.
    const cellModel = createCellModel()
    this._cellModel = cellModel
    this.lastFitGeometry = null
    this.lastLocalGridSize = null

    session.onEffect((effect) => {
      if (
        this.session !== session ||
        this._cellModel !== cellModel ||
        effect.sessionId !== session.sessionId
      )
        return
      // OSC 133 B is an at-most-once observation from the backend's sole
      // terminal parser. It settles conventional startup and closes Ask's
      // prompt redraw interval; it never mutates authenticated lifecycle state.
      if (effect.kind === 'promptBoundary') {
        const requiredScreenRevision = effect.screenRevision
        if (requiredScreenRevision === undefined) {
          log.debug('nocx: prompt boundary dropped for carrying no screen revision', {
            pane: this.pane.paneId,
          })
          return
        }
        if (
          (this._heldHiddenFrame?.revision ?? 0) >= requiredScreenRevision &&
          this._heldHiddenFrame !== null
        ) {
          this._applyHeldHiddenFrame()
        }
        const acceptedScreenRevision = cellModel.current()?.revision ?? 0
        if (acceptedScreenRevision < requiredScreenRevision) {
          // HELD, NOT DROPPED (nocx-atpw5.1.28). This boundary is the one that
          // ends the frozen screen's hold, and throwing it away left the hold
          // forever: `_screenHandbackAwaitingBoundary` stayed true, so the
          // finished command could never become the automatic attachment and
          // the ask left with an empty chip and nothing to read. The frame it
          // names is on its way; the accepted-frame handler applies it.
          this._deferredPromptBoundary = requiredScreenRevision
          log.debug('nocx: prompt boundary held until its screen revision is accepted', {
            pane: this.pane.paneId,
            required: requiredScreenRevision,
            accepted: acceptedScreenRevision,
          })
          return
        }
        this._applyPromptBoundary(requiredScreenRevision)
      }
      if (effect.kind === 'commandSnapshot') {
        this.snapshotStore.applyBackendSnapshot(effect.commandNames)
      }
      this._handleRuntimeEffect(effect)
    })
    const painter = this._painter
    const painterSurface = this._painterSurface
    const gestureRoot = this.scrollback?.scrollbackArea
    if (painter && painterSurface && gestureRoot) {
      this._selectionGesture = installLiveSelectionGesture({
        model: cellModel,
        painter,
        surface: painterSurface,
        gestureRoot,
        surfaceId: this.pane.paneId,
        mouseReportingActive: () => this.mouseReporting,
        focusInput: () => this._intentInput?.focus(),
        copy: (text) => {
          if (shouldCopy(text)) {
            this.clipboard.writeText(text).catch((e) => {
              console.warn('nocx: clipboard write failed (live cell selection)', e)
            })
          }
        },
      })
    }
    installPaneScreenSeam()
    paneScreenReaders.set(session.sessionId, () => readPaneScreen(cellModel, this._lastReport))
    paneScreenMappings.set(session.sessionId, () => {
      const snapshot = cellModel.current()
      return snapshot === null ? null : createMapping(snapshot)
    })
    let reportedBufferKind: 'normal' | 'alternate' | null = null
    const acceptFrame = (frame: SessionFrame): void => {
      if (this.session !== session || this._cellModel !== cellModel) return
      const model = cellModel
      try {
        const previous = model.current()
        const result = model.apply(frame)
        if (!result.ok) {
          log.debug('nocx: screen frame refused', {
            pane: this.pane.paneId,
            refusal: result.refusal,
          })
        } else {
          // THE FIRST ACCEPTED FRAME OF THIS BINDING ENDS THE PANE'S WAIT
          // (ALX-3211): the pane has a screen to draw now, so a card saying it
          // is waiting would be a fact about a state that has passed.
          if (previous === null) this._syncPaneWaiting()
          this._showInitialRemoteGrid()
          // Latest-value metadata is consumed only with an accepted frame:
          // its title/cwd and cell rows belong to the same backend revision.
          this._resetFrameMetadataSession(session.sessionId)
          this.scrollback?.blockManager.acceptOutputStartFrame(result.snapshot)
          this.scrollback?.outputAnchorChanged()
          this.cols = result.snapshot.geometry.cols
          this.rows = result.snapshot.geometry.rows
          const geometry = result.snapshot.geometry
          this._rememberAcceptedGeometryDpr(geometry)
          this._updateGridOwner(result.snapshot.geometry)
          const geometryChanged =
            previous === null ||
            previous.geometry.cols !== geometry.cols ||
            previous.geometry.rows !== geometry.rows ||
            previous.geometry.cellWidthPx !== geometry.cellWidthPx ||
            previous.geometry.cellHeightPx !== geometry.cellHeightPx
          if (geometryChanged) {
            this.scrollback?.cellMetricsChanged()
            // A buffer switch is presentation, not a resize request
            // (ADR-92zzg2y2). Normal-buffer frames still reassert this
            // window's measured grid when another client changes it.
            const metricsChanged =
              previous === null ||
              previous.geometry.cellWidthPx !== geometry.cellWidthPx ||
              previous.geometry.cellHeightPx !== geometry.cellHeightPx
            const normalGridChanged =
              previous?.state.bufferKind === 'normal' &&
              result.snapshot.state.bufferKind === 'normal'
            if (metricsChanged || normalGridChanged) {
              this._scheduleResizeReport()
            }
            // The same screen on a new grid, and the shell's own redraw
            // after SIGWINCH, are not something writing: retake the baseline.
            if (this._screenHandbackSnapshot !== null) {
              this._screenHandbackSnapshot = result.snapshot
              this._screenHandbackRevision = result.snapshot.revision
            }
          }
          this.scrollback?.blockManager.noteCommandOutput()
          this._liveHistory?.noteOutput()
          // Only normal-buffer output can be unread work in another tab.
          // Alternate-buffer frames are commonly full-screen redraws; an
          // explicit bell effect still requests attention independently.
          if (result.snapshot.state.bufferKind === 'normal') host.requestAttention()
          if (
            (geometry.cellWidthPx <= 0 || geometry.cellHeightPx <= 0) &&
            this.liveCellMetrics() !== null
          ) {
            this._paintFrame(result.snapshot)
            this.scheduleLiveResize()
          } else {
            this.scheduleLiveResize()
            this._paintFrame(result.snapshot)
          }
          const bufferKind = result.snapshot.state.bufferKind
          if (this._bufferType !== bufferKind) this._applyBufferKind(bufferKind)
          if (reportedBufferKind !== bufferKind) {
            this.reportLaneBufferKind(bufferKind)
            reportedBufferKind = bufferKind
          }
          if (frame.state.title !== null) this._applyTerminalTitle(frame.state.title)
          if (frame.state.cwd !== null) this._applyTerminalCwd(frame.state.cwd.path)
          // A boundary can arrive before the frame it names. This accepted
          // frame is that state, and applying it here settles the handback
          // the boundary was about (nocx-atpw5.1.28).
          this._applyDeferredPromptBoundary()
          // The chord may have landed before the repaint that makes the
          // frozen owner eligible. This accepted frame is that state.
          this._offerPendingAutomaticAttachment()
        }
      } catch (err) {
        // apply refuses malformed shapes, but a document hostile enough to
        // throw inside it must not throw out of the socket handler either.
        log.debug('nocx: screen frame could not be applied', {
          pane: this.pane.paneId,
          error: err instanceof Error ? err.message : String(err),
        })
      }
    }
    this._acceptFrame = acceptFrame
    session.onScreenFrame((frame: SessionFrame) => {
      if (!isCurrent()) return
      // A HIDDEN PANE DOES NOT SPEND THE THREAD THE PERSON IS USING
      // (nocx-07ymy). Applying a frame costs about 0.8–1.1 ms on this thread
      // — it is the decode of a whole 100×30 grid — and a hidden pane paints
      // none of it. Measured 2026-11-05 in a headless Chromium against a real
      // backend: one hidden tab repainting at ~300 frames/s spent 27–32 % of
      // the page's main thread inside this socket handler, and the tab beside
      // it saw its keystroke-to-task delay rise from 20 ms to 35 ms and a
      // command's output arrive 2.2× later. Frames are explicitly coalescable
      // (ADR-0066) and every one of them is a whole snapshot, so keeping only
      // the newest and applying it once per animation frame is lossless for
      // what a pane shows — the same cadence the visible pane's paint already
      // runs at.
      if (!this._active) {
        this._holdHiddenFrame(frame)
        return
      }
      acceptFrame(frame)
    })
    // MEASURE THE GRID WHEN THE GRID HAS CHANGED, which is not when the
    // bytes were handed over. The former byte parser applied writes
    // asynchronously, so its measurement could run before it updated the
    // grid — it read the old
    // grid and sized the live region to it. A command that prints
    // everything in one chunk therefore ran at the size it had before its
    // output existed, and the whole output appeared at once when the block
    // froze: `seq 1 10` measured three rows while running and 11 lines
    // frozen, and the block leapt 153px up the pane at the end of a command
    // that had already finished (2026-08-19 frame capture). Nothing else
    // could correct it, because for a fast command there is no next chunk.
    // THE HELD WINDOW, and the two moments the pane's own input is looked at:
    // the INTENT handler below (the person's keyboard, an IME commit, a focus
    // change — the element owns all of it since nocx-zg3k3.3.1) and the byte
    // handler further down, which is what is left of the client's own writes.
    //
    // The editor captures keys while it is visible and the element is not
    // focused, so these only arrive in RAW mode.
    //
    // Held, never dropped, while a submitted command is still on its way to
    // the pty: the keyboard changed hands at the commit and the command
    // goes out an RPC later, so these bytes belong AFTER it (_heldRaw).
    //
    // DROPPED, never held, while the axis reads `starting` (nocx-ui8q6.1):
    // that is a different mechanism for a different moment. `_heldRaw`
    // reorders bytes around a submit that WILL be sent; a keystroke typed
    // before the shell has proved itself has nowhere good to land — the
    // owner rejected queueing it for later delivery on 2026-09-10 ("хранить
    // там какие-то клавиши, а потом их куда-то отправлять — это странная
    // идея"). So it is read, and then it is gone.
    //
    // AND A Ctrl-C IN THE WINDOW CANCELS THE SUBMISSION (nocx-xn63t.6.12):
    // the command is never written, so nothing reaches bash behind it. The
    // defect this closes is a byte-order one — upstream bash 5.2 checks QUIT
    // while its parser consumes an accepted line and resumes from the index
    // its readline buffer had reached, so `command\r\x03` delivered back to
    // back ran the command's SUFFIX (CI run 35190081902 ran `cho RACE...` for
    // a typed `echo RACE...`). Holding the interrupt and flushing it
    // immediately behind the command is precisely that ordering, so the
    // interrupt is not held and not flushed: it is the person's own "this
    // line is not to run".
    // THE PERSON'S KEYBOARD, AS INTENT (nocx-zg3k3.3.1). The element above owns
    // every key, IME commit and focus change, and what reaches here is what the
    // person DID: a physical key with its modifiers, or the text the layout
    // produced. Nothing here encodes a byte, and nothing here consults a mode —
    // the runtime owns both (ADR-0065/0066).
    //
    // Renderer-originated bytes never enter the PTY. Human input travels only
    // as structured session intents; terminal protocol replies belong to the
    // backend emulator (ADR-0066).
    // The pane's classification, for an enrolled agent pane. Registered
    // beside the exit handler and before anything else touches the
    // session: the backend replays the current observation immediately
    // after an attach, so a subscription made later would miss the state
    // of a pane that then sits still — which for a settled agent is
    // forever.
    session.onObservation((observation) => {
      if (!isCurrent()) return
      this.hooks.onPaneObservationChange?.(observation.state, observation.children ?? [])
    })
    session.onExit((exit) => {
      // The previous shell may finish tearing down after a pane swap.
      if (!isCurrent()) return
      // The open order ends the replaced shell while this pane is still
      // claiming its replacement (ALX-3882). Handle that exit after the
      // claim settles if the pane still belongs to the ended shell.
      if (
        this._promotingSession !== null &&
        this.session === session &&
        exit.cause !== 'interrupted' &&
        exit.cause !== 'backend-restarted'
      ) {
        this._deferredSwapExit = { session, exit }
        return
      }
      this._handleSessionExit(session, exit)
    })
    session.onInputStalled(() => {
      if (!isCurrent()) return
      // The backend is dropping what this tab sends. Say so: a terminal
      // that swallows keystrokes in silence is indistinguishable from one
      // that is simply ignoring the person at it (nocx-o2le).
      log.warn('nocx: session input stalled', { sid: session.sessionId })
      showToast({
        level: 'danger',
        message: t(
          'terminal.input.stopped',
          'This connection has stopped accepting input — keystrokes are being dropped.',
        ),
      })
    })
    session.onReset(() => {
      if (!isCurrent()) return
      reportedBufferKind = null
      this._projections?.reset()
      this.lifecycle.reset()
    })
    // The recovery guard belongs to the session binding that opened it.
    this._sessionExited = false
    this._recoveryAcking = false
    this._recoveryAckClaim = null
    // The ownership projection reads the session, so a bind that just put one
    // in place runs it now: an integrated prompt shows the composer the held
    // keys belong in.
    this._syncLifecycleOwnership()
    // A RAW SHELL HAS NO PROMPT TO WAIT FOR. Held keys go to its stdin now;
    // an integrated one waits for prompt_ready (the lifecycle handler below
    // releases them into the composer then).
    if (!this._bind.awaitsIntegration) this._applyTypeAhead(this._connectionCondition)
    const bound = this._finishBind('bound')
    // THE FIRST BIND IS THE BARRIER A LATE PROOF WAITS ON (ALX-2174): only now
    // is a quiet swap seen before it allowed to take the pane.
    this._resumePendingOpenOrderSwap()
    return bound
  }

  private _handleSessionExit(session: SessionHandle, exit: SessionExit): void {
    this._bind.panels.abort()
    if ('restored' in exit && exit.restored) {
      this._restoreParkedLocal(exit.restored)
      return
    }
    // The handle delivers the backend's session end. The store keeps the
    // explicit restart verdict separate from connection observations, so
    // the head can offer ordinary open again without inventing a binding.
    this._connectionStore.sessionEnded(exit)
    if (
      exit.cause === 'backend-restarted' &&
      this._connectionHead === null &&
      this._paneTarget !== null
    ) {
      this._mountConnectionHead(this._paneTarget)
    }
    log.info('nocx: session exited', {
      sid: session.sessionId,
      cause: exit.cause,
      ...(exit.cause === 'exited' ? { status: exit.status } : {}),
    })
    // The session is gone: an origin naming it would name a machine
    // that no longer exists (B.9). True for a clean exit AND a loss.
    this._sessionExited = true
    this._syncRemoteBridgeSession()
    // The screen this session was painting ends with the session, whatever
    // the cause (nocx-djx1u): the generation moves on, so no later delivery
    // can hold its rows for a frame that will never arrive.
    this._screenGeneration++
    this.scrollback?.blockManager.setStepOutputFrame(null, this._screenGeneration)
    this._submittedAwaitingStart = false
    this._cancelDeferredShellSubmissions()
    this.hooks.onActiveOriginChange?.()
    this._projections?.reset()
    this.lifecycle.reset()
    if (exit.cause === 'exited' && exit.plainSSH === true && exit.status !== 0) {
      this.scrollback?.blockManager.releaseHeldRows()
      this._connectionHead?.setPlainExitStatus(exit.status)
      return
    }
    if (exit.cause === 'interrupted' || exit.cause === 'backend-restarted') {
      // AND THE HELD ROWS COME BACK (nocx-djx1u). The running block's body
      // holds the rows its painted screen has not passed; the screen that
      // was going to pass them is on a channel that just failed, so the body
      // takes every row the record holds rather than waiting for a frame
      // that may never come. Measured in e2e/connection-overlay.spec.ts: a
      // cut mid-command left nine of forty-one rows out of the block for the
      // rest of it.
      this.scrollback?.blockManager.releaseHeldRows()
      // A loss is not a close (nocx-ictcq): the channel is gone, the host
      // unreachable, a handshake expired, or a reattach failed — the work
      // in the tab and the evidence of what happened must survive. The tab
      // stays with its scrollback readable, and WHICH state it is in is the
      // connection owner's answer: this handler releases what belonged to
      // the screen and lets the head say why. The renderer no longer owns a
      // `lost` flag of its own (task 5.5, ADR-ba6xet1b).
      return
    }
    // An exit without a restored binding leaves the pane empty.
    this._parkedLocal?.handle.forgetParkedPane()
    this._parkedLocal = null
    this.host?.requestClose()
  }

  // ── Live-region sizing ────────────────────────────────────────────────

  private liveResizeFrame = 0

  /**
   * Re-measure the live region on the next frame.
   *
   * Coalesced to one animation frame because a busy command delivers dozens of
   * chunks per frame and every one of them would otherwise read the grid and
   * write a style — a layout thrash on the hot path, for a height that can only
   * be painted once per frame anyway.
   */
  /**
   * Tell the tab its opening is over, once.
   *
   * Before this, output arriving in a pane nobody is looking at is the shell
   * starting up — and after a reload that is EVERY pane, so every tab but
   * the active one wore an unread mark for output nobody had missed.
   */
  private _settle(): void {
    if (this._settled || this._disposed) return
    this._settled = true
    clearTimeout(this._settleTimer)
    this._settleTimer = undefined
    this.host?.contentSettled()
  }

  /** Metrics come from the accepted backend grid, never a second terminal
   *  emulator. The CSS row box is the painter's actual row pitch; device-pixel
   *  dimensions remain the wire's authoritative resize unit. */
  private liveCellMetrics(): {
    cellWidth: number
    cellHeight: number
    deviceCellWidth: number
    deviceCellHeight: number
  } | null {
    const geometry = this._cellModel?.current()?.geometry
    const dpr = displayDpr()
    // Accepted pixels remain authoritative. Before the first frame, measure
    // the same font probe the painter uses, not a default grid that would
    // resize the shell after its startup output has already been printed.
    // A restored full-screen pane's first frame can lack pixel metrics
    // (nocx-1ebrs.42). Retain the painter's row boxes for that fallback;
    // row width is the last resort after the shared font probe.
    const acceptedCellWidth = geometry?.cellWidthPx ?? 0
    const acceptedCellHeight = geometry?.cellHeightPx ?? 0
    // A fallback read immediately after a paint forces layout even when
    // neither value is used. A partial frame needs at most one rectangle.
    const bounds =
      acceptedCellWidth <= 0 || acceptedCellHeight <= 0
        ? this._painterSurface
            ?.querySelector<HTMLElement>('.term-grid-row')
            ?.getBoundingClientRect()
        : undefined
    const rowHeight = bounds?.height
    const rowWidth = bounds?.width
    const measurementHost = this.scrollback?.scrollbackInner
    // The accepted frame remains the source metric. If the local display
    // scale changed since a matching report produced it, convert its device
    // units without changing the accepted snapshot.
    const acceptedDpr = this._acceptedGeometryDpr ?? dpr
    const committedScale = dpr / acceptedDpr
    const measuredAdvance =
      measurementHost && acceptedCellWidth <= 0 ? measureNaturalAdvance(measurementHost) : 0
    const naturalCellWidth =
      measuredAdvance > 0
        ? measuredAdvance
        : rowWidth !== undefined && rowWidth > 0 && geometry && geometry.cols > 0
          ? rowWidth / geometry.cols
          : 0
    const deviceCellWidth =
      acceptedCellWidth > 0
        ? Math.ceil(acceptedCellWidth * committedScale)
        : naturalCellWidth > 0
          ? Math.ceil(naturalCellWidth * dpr)
          : 0
    const naturalLineHeight =
      acceptedCellHeight > 0
        ? 0
        : rowHeight && rowHeight > 0
          ? rowHeight
          : measurementHost
            ? measureNaturalLineHeight(measurementHost)
            : 0
    const deviceCellHeight =
      acceptedCellHeight > 0
        ? Math.ceil(acceptedCellHeight * committedScale)
        : Math.ceil(naturalLineHeight * dpr)
    if (deviceCellWidth <= 0 || deviceCellHeight <= 0) return null
    return {
      cellWidth: devicePxToCssPx(deviceCellWidth, dpr),
      // ONE row pitch (nocx-zg3k3.20): the accepted geometry's, the number the
      // cursor, the selection and hit-testing are placed by (painter/mapping.ts).
      // It used to be the DOM row's own height whenever geometry existed — the
      // font's line box, while the geometry is that box rounded UP to device
      // pixels. At a display ratio of 1.8 that was 16.797px against 17.222px,
      // and the cursor drifted 0.42px a row: half a row low at the bottom of a
      // tall pane, and on another row entirely by the fortieth.
      cellHeight: devicePxToCssPx(deviceCellHeight, dpr),
      deviceCellWidth,
      deviceCellHeight,
    }
  }

  /** Live block height starts at the backend's accepted output anchor. The
   *  prompt echo and earlier screen rows are outside the running output. */
  private liveContentHeight(painted = this._cellModel?.current()): number | null {
    // THE PAINTED SNAPSHOT, not whatever the model holds now. `_flushPendingPaint`
    // passes the frame it is about to draw: sizing the box from a NEWER
    // accepted revision measured rows the painter had not painted, so the box
    // could shrink or grow one frame away from its own rows — measured on
    // WebKit in an ssh session, a block that grew by one committed row while
    // the box lost one, and every visible row moved down 17px.
    const snapshot = painted
    const metrics = this.liveCellMetrics()
    if (!snapshot || !metrics) return null
    let lastTextRow = -1
    for (let y = 0; y < snapshot.rows.length; y++) {
      if (snapshot.rows[y].cells.some((cell) => cell.hasText)) lastTextRow = y
    }
    // Keep the cursor only when it follows the visible output directly. A
    // cursor left at the bottom of a tall screen after a short command must
    // not make the blank rows between output and cursor part of its live box.
    const cursorFollowsOutput = lastTextRow >= 0 && snapshot.cursor.y <= lastTextRow + 1
    const lastRow = cursorFollowsOutput ? Math.max(lastTextRow, snapshot.cursor.y) : lastTextRow
    // Return the full painted-grid height through the output tail. The
    // controller removes the backend-anchored echo offset once when it sizes
    // the clipped live body.
    return Math.max(0, lastRow + 1) * metrics.cellHeight
  }

  private scheduleLiveResize(): void {
    if (this.liveResizeFrame !== 0) return
    this.liveResizeFrame = requestAnimationFrame(() => {
      this.liveResizeFrame = 0
      if (this._disposed || !this._cellModel || !this.scrollback) return
      // Height first, refit second, and the order is the whole point. Reaching
      // the ceiling collapses the editor, which grows the scroller — so the
      // usable height is only correct AFTER the box is sized. Refitting first
      // meant the grid stayed at the old size until the next chunk of output
      // arrived, and `top` refreshes every three seconds: the pane visibly
      // re-laid itself several seconds after the program started.
      //
      // Sized here too, from the model this pass reads, and again in the paint
      // batch: both writes are committed by the SAME frame — one in this
      // callback, one in the painter's — so the box and the rows it shows are
      // never split across two paints. This is the structural half (a ceiling
      // reached, a pane that changed shape under a running program); the paint
      // batch is the half that follows output.
      this.scrollback.setLiveHeight(this.liveContentHeight())
      this.refitIfResized()
    })
  }

  /**
   * The painter's one feed: join a revision to the batch, paint the LATEST
   * one per animation frame.
   *
   * Frames arrive coalesced per revision (AD-10's delivery classes), but
   * several can still land in one tick — a program repainting at full speed
   * publishes faster than frames come. Painting each revision as it arrives
   * would spend DOM work on states nobody could have seen; painting only
   * the latest bounds the work to one pass per frame, which is the acceptance
   * criterion's "changes batched into animation frames". The row-level diff
   * inside the painter makes the pass cheap: an unchanged row keeps its DOM.
   *
   * Everything that asks "what does the screen SAY" (selection, links, the
   * column count the history pages address) reads the accepted revision; the
   * painter and the pixel mapping answer "where is that on my glass" from the
   * same one, because the pane's rectangle is the same in every mode
   * (ADR-92zzg2y2).
   */
  private _paintFrame(snapshot: ScreenSnapshot): void {
    // THE ONE WATCHER FRAMES FLOW THROUGH (nocx-zg3k3.10.4): a column
    // change is a reflow, and a reflow renumbers the emulator's history
    // under the reader (ADR-0078) — the surface drops its pages rather
    // than show rows at addresses that no longer exist. A rows-only
    // change renumbers nothing.
    if (snapshot.geometry.cols !== this._paintedCols) {
      this._paintedCols = snapshot.geometry.cols
      this._liveHistory?.reflowed()
      this.scrollback?.reflowed()
    }
    // OUTPUT THAT LANDS ON THE SELECTED CELLS ENDS THE SELECTION
    // (nocx-1ebrs.19): the highlight must describe the text under it, and the
    // gesture compares the new frame with the snapshot the selection was
    // captured on.
    this._selectionGesture?.screenChanged(snapshot)
    // THE ARMED LINK'S UNDERLINE NAMES THE TEXT UNDER IT (nocx-1ebrs.48):
    // output that moved the row under a still pointer re-derives the hover,
    // before the frame paints it.
    this._detachLinks?.screenChanged()
    // Hidden tabs still accept every frame and run the bookkeeping above.
    // Only the live painter waits; showing the pane reads the current model.
    if (!this._active || this._disposed) return
    this._pendingPaint = snapshot
    if (this._paintFrameHandle !== 0) return
    this._paintFrameHandle = requestAnimationFrame(() => {
      this._paintFrameHandle = 0
      this._flushPendingPaint()
    })
  }

  /**
   * Paint the frame this pane is holding, now.
   *
   * The batch's own body, reachable from outside the animation frame it
   * normally runs in. A running block's body is TWO paints — this grid and
   * the rows the durable record took (below it, in `.cmd-output`) — and the
   * rows are fetched after their `block.grew`, so they land in a TASK while
   * the grid waits for a frame. Whoever paints the rows therefore has to see
   * the screen they belong to first, or the frame that is shown has the
   * committed rows painted OVER rows the grid still shows: measured in the
   * e2e container at apt's pace, every batch left `Get:002, Get:003,
   * Get:004, Get:001, Get:002…` visible for a frame — the output running
   * backwards at the joint, which is the twitch the owner reported.
   */
  private _flushPendingPaint(): boolean {
    const pending = this._pendingPaint
    this._pendingPaint = null
    if (pending === null || this._disposed || !this._active) return false
    this._painter?.apply(pending)
    this._lastPaintedBaseRow = pending.state.baseRow
    this._lastPaintedRevision = pending.revision
    // THE BOX AND THE ROWS IT SHOWS ARE ONE PAINT (owner, 2026-11-08: "the
    // room for the new rows is made a frame before the rows are drawn"). The
    // live region's height is derived from the frame being painted — its last
    // row of text — so it is set here, in the same frame as the painter's
    // rows, never in a later animation frame of its own. A separate pass grew
    // the box after the rows had already been painted into it and the scroll
    // re-pinned to a height the frame before had not had; on a burst of ten
    // rows that was a step of 170px with the newest rows clipped until it
    // landed.
    this.scrollback?.setLiveHeight(
      this.liveContentHeight(pending),
      // THE ONE DOOR THAT PAINTED THE ROWS. Every other sizing pass re-applies
      // this height, so a box can never take a measurement the grid has not
      // drawn (nocx-4y82c.1.1).
      true,
    )
    this._widenRunningRowsToScreen()
    this.scrollback?.blockManager.setStepOutputFrame(pending, this._screenGeneration)
    // A REPAINT CHANGES WHAT THE MEASUREMENT READS (nocx-1ebrs.42). The
    // output-driven resize path runs its refit in a frame scheduled BEFORE
    // this one, so a pane whose first accepted frame is also its first
    // paint — the restored tab — was always measured against rows that did
    // not exist yet. Re-measure once the rows are up: the fit's own guards
    // make a rectangle that did not change a no-op, and the rAF dedupe
    // makes the second schedule free.
    this.scheduleLiveResize()
    return true
  }

  /**
   * How many of a running block's stored lines the painted screen has passed
   * — or null when this pane has no live screen to hold them for.
   *
   * The record's index space starts at the block's first output row — the
   * backend's `block.grew` `From` counts from the same absolute row space
   * `outputStart` names, which the e2e container confirmed frame by frame —
   * so the count is the painted screen's base row less that start.
   *
   * THE HOLD IS A FUNCTION OF A LIVE SCREEN, NEVER A REMEMBERED NUMBER
   * (nocx-djx1u). It exists for one situation: the record is written as a row
   * leaves the emulator's screen, and the frame showing that row gone can
   * still be in flight, so a burst would otherwise paint its rows twice — in
   * the body AND in the grid below it (e2e/output-jitter.spec.ts). Its premise
   * is a screen that is still arriving and will pass those rows; where there
   * is no such screen the premise is gone and holding is simply loss:
   * e2e/connection-overlay.spec.ts measured a block keeping the nine rows its
   * dead screen had passed out of the forty-one the record held, for the rest
   * of the command. So this answers a count only while
   *
   *   - the pane is attached and its session has not ended, and
   *   - the row space `outputStart` was measured in is the one being painted
   *     (the block's own screen generation),
   *
   * and the position it does have is the block's own row space — a screen the
   * block opened on has passed no row of it yet, which is a count of zero, not
   * an absence. A bind installs a fresh screen (a new model, no frame yet) and
   * a loss ends the old one, each in its own step; both steps also release the
   * rows already held (`BlockManager.releaseHeldRows`), so the release and the
   * new state land together. Once a generation has passed, the count cannot
   * come back for that block: the rows were already painted, and a later
   * number would only take them away again.
   */
  private _rowsTheScreenPassed(rec: BlockRecord | null): number | null {
    // THE BLOCK'S FIRST OUTPUT ROW, before and after the frame places it. The
    // anchor's `row` is already absolute in the shared screen coordinate
    // (screenRowAnchorLocked emits base + cursorRow), so a delivery that lands
    // before the frame that places the anchor can still be held against the
    // painted screen (nocx-4y82c.1.1).
    const start = rec?.outputStart ?? rec?.outputAnchor?.row
    if (rec === null || start === undefined) return null
    if (!this._hasUsableSession || this._sessionExited) return null
    // The generation the anchor ARRIVED in is the one its row belongs to; the
    // placed frame's generation is the same one once it lands.
    if ((rec.outputScreen ?? rec.outputAnchorScreen) !== this._screenGeneration) return null
    const snapshot = this._cellModel?.current()
    if (snapshot === null || snapshot === undefined) return null
    // THE PAINTED SCREEN'S ROW, not the model's: a frame can be accepted and
    // not painted yet, and the body must stop where the grid it is joined to
    // stops. Falls back to the model only before the first paint.
    const base = (this._lastPaintedBaseRow ?? snapshot.state.baseRow) - start
    // THE ROWS THE BOX HIDES AT THE TOP ARE PART OF THE BODY TOO
    // (ADR-92zzg2y2). The live grid is translated by what its box does not
    // show; the rows above the box are still screen rows, and the stored body
    // above the box must paint them or a row that leaves the screen top is
    // one row lower when it lands in the body than it was in the grid — the
    // owner's "output moves down" frame. `hiddenScreenRows` is that
    // translation in whole rows, taken from the frame the grid was painted
    // from. Before the screen reaches the block's first output row the sum is
    // negative and zero is the answer: nothing the record holds has left the
    // screen yet.
    const hidden = this.scrollback?.hiddenScreenRows ?? 0
    return Number.isSafeInteger(base) ? Math.max(0, base + hidden) : null
  }

  /** Paint the running block's held rows as the painted screen passes them —
   *  the other half of `applyStoredRows`'s `upTo` — and hold the tail. Runs
   *  in the same frame as the grid's own paint, so the block's body is never
   *  a screen behind or ahead of the grid it is joined to. An answer of null
   *  is the release, and it is applied here as well: a repaint that has no
   *  screen to wait for takes every row the record holds. */
  private _widenRunningRowsToScreen(): void {
    const sb = this.scrollback
    // THE BLOCK THE GRID IS JOINED TO, not the running slot: the logical
    // freeze clears `runningBlock` while the card is still the running
    // presentation, and the body's hold must follow the painted screen for
    // as long as the two are one block (nocx-4y82c.1.1).
    const rec = sb?.blockManager.liveBlock ?? null
    if (!sb || rec === null || rec.attemptId === undefined) return
    const upTo = this._rowsTheScreenPassed(rec)
    if (!sb.blockManager.holdStoredRows(rec.attemptId, upTo)) return
    sb.scrollToBottomIfFollowing()
  }

  // ── B.5 viewport delivery ─────────────────────────────────────────────

  private _latestViewport: ContentViewport | null = null
  private _mounted = false

  viewportChanged(viewport: ContentViewport): void {
    if (this._disposed) return
    this._latestViewport = viewport
    // Pass the authoritative viewport to the renderer (B.5). The renderer
    // computes cols/rows from its own cell metrics; the shared guard below
    // makes equal usable geometry a no-op, so this presentation driver and
    // the live-region output driver never re-fit the same rectangle.
    if (this._mounted) {
      // ADR-3kqrem7v: the pane changed, so recompute its one desired
      // rectangle. Output and buffer changes never own another rectangle.
      this.fitUsableViewport(this.usableViewport(viewport))
      // And the live BOX, not only the grid inside it. The pane changing size
      // is the one resize the live-region path never heard about: it runs off
      // parsed output, and a resize produces none until the program repaints.
      // A terminal that owns the pane — a markerless session, an alt-screen
      // program — is sized from the scroller, so without this the box kept the
      // height the pane had when its mode began while the grid was refitted
      // against the new one: rows the pty has and the box cannot show.
      this.scheduleLiveResize()
    }
  }

  /**
   * The delivered viewport, less the chrome the grid can never be shown in.
   *
   * B.5 says this class does not interpret container geometry, and it still
   * does not: the pane's box is handed to it. What it subtracts is its OWN
   * furniture — the editor is a flex sibling inside the pane, so the scroller
   * that displays the grid is shorter than the pane by exactly the editor's
   * height.
   *
   * Measured while `top` ran: the pane was 682px, the editor 76, the scroller
   * 606 — and the grid had been fitted to the full 682, producing a 665px
   * screen. `top` filled all of its rows and the bottom four had nowhere to be
   * drawn. Clamping the live region cannot fix that; it only decides where the
   * clipping happens. The grid has to be the size of the space it is shown in
   * (nocx-6w4z).
   *
   * The width is the same statement one axis over, and it was left unmade until
   * nocx-vydj. The delivered width is `pane.getBoundingClientRect().width`, a
   * BORDER box — it counts the `padding: 0 10px` on `.pane`, which is breathing
   * room around the text and not space the grid may use. `cols` was therefore
   * computed from 20px that do not exist, and the last columns were laid out
   * past the right edge of `.terminal-live-inner`, whose `overflow: hidden` cut them
   * mid-glyph.
   *
   * That it read as a Wails-only defect is the scrollbar gutter: measured at a
   * 1232px pane, `.scrollback-area` is 1212 wide in both engines, but its
   * clientWidth is 1202 in Chromium and 1212 in WebKit, because
   * `scrollbar-gutter: stable` reserves in one and is ignored by the other. Same
   * build, same grid, two different overhangs — 20px in a browser, 10 in
   * WKWebView. Neither is correct, and subtracting a constant for the padding
   * would have fixed only the browser.
   *
   * `clientWidth` of the scroller answers both at once: it is the content box,
   * so the pane's padding is already gone, and it excludes the scrollbar
   * whether or not the engine reserved one.
   */
  /** The last usable CSS rectangle either fit driver fitted, so a fit made
   *  by one path is visible to the other. Two independent guards — the
   *  presentation delivery above and the live-region output path below — is
   *  how a pane fit followed by identical output frames re-fits the same
   *  rectangle a second time. null until the first fit. */
  private lastFitGeometry: { width: number; height: number } | null = null
  /** The most recent grid this window derived from its own measured viewport.
   *  An accepted frame may instead describe another attached client's grid. */
  private lastLocalGridSize: { cols: number; rows: number } | null = null

  /**
   * The size report this window would send now: its locally fitted grid and
   * the cell metric in the wire's own unit — the whole text area in device
   * pixels, columns × the committed device-cell metric (TIOCSWINSZ's
   * ws_xpixel/ws_ypixel; internal/session/size.go states the unit, and the
   * shared cell-geometry helper decodes it).
   *
   * The open reports before any frame provides pixel metrics. When accepted
   * frame geometry is unavailable, the shared cell probe supplies them; after
   * binding, the same helper serves every resize report. Zero remains honest
   * before the first layout rather than inventing a metric.
   *
   * Every send door (open and resize) computes the report here, at the moment
   * it sends, so the pane-screen seam publishes the same value as `reported`.
   */
  private _lastReport: SessionSize | null = null
  private _lastReportDpr: number | null = null
  private _acceptedGeometryDpr: number | null = null

  private _reportedSize(): SessionSize {
    const metrics = this.liveCellMetrics()
    // THE GRID REPORTED IS THE ONE THIS WINDOW MEASURED (nocx-xn63t.6.35).
    //
    // `this.cols`/`this.rows` are not that grid: an accepted frame writes
    // them, on purpose, so a pane that has measured nothing of its own still
    // knows what the session runs at. A report read out of them is therefore a
    // report read out of whichever wrote last — so a program that keeps
    // painting (an agent's TUI, `top`, anything working in a tab nobody is
    // looking at) lands a frame inside the settle window and puts the
    // SESSION's grid back into the report that was armed to change it.
    //
    // An agent's pane is where that is not an occasional race but the normal
    // state: the backend opens a worker's session at participantCols x
    // participantRows (internal/app/workers.go, 120x40) and says of it "the
    // first client to attach reports its own geometry and the session
    // resizes". An echoed report cannot keep that promise — it goes out
    // identical to the size the session is already running at, and the wire
    // dedupes the whole report (ipc.sendResize) — so that pty never moved
    // while the quiet shell beside it followed every window resize.
    //
    // `lastLocalGridSize` is exactly what is wanted here, and the fit is its
    // only writer. Null — nothing measured yet — keeps the old answer, the
    // accepted grid, which is the only true size such a window has: reporting
    // this class's own 80x24 seed would shrink a session over a pane nobody
    // has laid out (nocx-eidfb.3).
    const grid = this.lastLocalGridSize ?? { cols: this.cols, rows: this.rows }
    const report = {
      cols: grid.cols,
      rows: grid.rows,
      xpixel: metrics ? grid.cols * metrics.deviceCellWidth : 0,
      ypixel: metrics ? grid.rows * metrics.deviceCellHeight : 0,
    }
    this._lastReport = report
    this._lastReportDpr = displayDpr()
    return report
  }

  /**
   * Remember the display scale for committed device metrics. A frame matching
   * this window's latest report carries that report's DPR; an unrelated frame
   * may belong to another attached display and must not rebase this one.
   */
  private _rememberAcceptedGeometryDpr(geometry: SessionFrame['geometry']): void {
    if (geometry.cellWidthPx <= 0 || geometry.cellHeightPx <= 0) return
    const report = this._lastReport
    const matchesReport =
      report !== null &&
      this._lastReportDpr !== null &&
      report.cols === geometry.cols &&
      report.rows === geometry.rows &&
      report.xpixel === geometry.cols * geometry.cellWidthPx &&
      report.ypixel === geometry.rows * geometry.cellHeightPx
    if (matchesReport) {
      this._acceptedGeometryDpr = this._lastReportDpr
    } else if (this._acceptedGeometryDpr === null) {
      this._acceptedGeometryDpr = displayDpr()
    }
  }

  /**
   * The one debounced report path. The report is computed when the timer
   * FIRES, not when it is armed, so the settle window always sends what is
   * true at the end of it; the session handle is read at the same moment,
   * never captured — a reconnect replaces the handle underneath this
   * callback, and a resize sent to the session that died would size
   * nothing. A grid this window BORROWED is not a measurement this window
   * made (nocx-eidfb.3): the schedule is skipped entirely.
   */
  private _scheduleResizeReport(): void {
    clearTimeout(this.resizeTimer)
    this.resizeTimer = window.setTimeout(() => {
      // A resize makes the shell redraw its prompt, and that redraw arrives
      // on `session.onData` looking exactly like output the user has not
      // seen. It is not: we asked for it. Switching the strip from vertical
      // to horizontal resizes every pane at once, so every inactive tab lit
      // its activity indicator for something the user did to the WINDOW
      // rather than to any tab (nocx-6w4z). A DEDUPED report sent nothing,
      // so it opens no echo window either — output then is output.
      const sent = this.session?.sendResize(this._reportedSize()) ?? false
      if (sent) this.echoUntil = Date.now() + RESIZE_ECHO_MS
    }, RESIZE_SETTLE_MS)
  }

  /**
   * Re-fit the grid when the space it is shown in has changed size.
   *
   * `viewportChanged` only fires when the PANE's geometry changes, and the
   * things that resize the grid's home are inside the pane: the editor
   * appearing, and the editor being taken away again when a program fills the
   * pane. Neither is a change the pane itself ever sees. The very first fit therefore ran while the
   * editor was still `display: none`, took the whole pane, and was never
   * revisited: 682px of grid living in a 606px scroller, four rows permanently
   * below the fold.
   *
   * No loop: fitting changes the row count, which changes the PTY size, which
   * produces output, which lands back here — and the usable height is the same,
   * so nothing refits.
   *
   * The guard covers WIDTH too since nocx-cwnz0, and that half needs its own
   * argument, because a width the fit can move is a width that can alternate.
   * It cannot: `usableViewport` reads `.scrollback-area`'s clientWidth minus
   * the live row's inline inset, and that box is `flex: 1 1 auto` inside the
   * pane — its width comes from the pane, never from the grid drawn in it, and
   * `overflow-x: hidden` keeps a wide grid from widening it. The one thing
   * that could move it is the vertical scrollbar appearing as rows change:
   * Chromium reserves the gutter (`scrollbar-gutter: stable`, style.css) and
   * macOS WebKit draws an overlay bar that occupies no width at all, but
   * WebKitGTK shows a 10px classic bar for a moment while a layout overflows
   * the scroller. That move is the scroller's alone, so the scroller's own
   * observer refits on it (nocx-zg3k3.30). Which is also why the two engines
   * disagreed by 10px in nocx-vydj and why clientWidth, not a subtracted
   * constant, is the number read here.
   */
  private refitIfResized(): void {
    const v = this._latestViewport
    if (!v) return
    this.fitUsableViewport(this.usableViewport(v))
  }

  /**
   * A frame can carry a grid another window measured. Keep that grid
   * scrollable until this window has a measured fit of its own; a frame that
   * matches our last fit is ours and uses the normal clipped layout.
   */
  private _updateGridOwner(geometry: SessionFrame['geometry']): void {
    const area = this.scrollback?.scrollbackArea
    if (!area) return
    const local = this.lastLocalGridSize
    if (local && local.cols === geometry.cols && local.rows === geometry.rows) {
      delete area.dataset.gridOwner
    } else {
      area.dataset.gridOwner = 'session'
    }
  }

  /**
   * Fit `usable` unless it is the rectangle either driver already fitted.
   *
   * One width/height decision shared by both fit paths: the renderer still
   * owns the CSS-pixel-to-grid conversion (B.5) and keeps its own cols/rows
   * dedupe, while this guard answers only "did the usable rectangle change",
   * so the two never disagree.
   */
  private fitUsableViewport(usable: ContentViewport): void {
    const metrics = this.liveCellMetrics()
    if (!metrics || usable.width <= 0 || usable.height <= 0) return
    const cols = Math.max(1, Math.floor(usable.width / metrics.cellWidth))
    // The height arrives as `rows * cell` from `_gridHeight`, so this is the
    // same count, not a second division (see `gridRows`).
    const rows = Math.max(1, gridRows(usable.height, metrics.cellHeight))
    const previousLocalGrid = this.lastLocalGridSize
    this.lastLocalGridSize = { cols, rows }
    const accepted = this._cellModel?.current()?.geometry
    if (accepted && (accepted.cellWidthPx <= 0 || accepted.cellHeightPx <= 0)) {
      this.scrollback?.cellMetricsChanged()
    }
    if (this.scrollback) delete this.scrollback.scrollbackArea.dataset.gridOwner
    const last = this.lastFitGeometry
    const sameViewport =
      last !== null && last.width === usable.width && last.height === usable.height
    // Accepted frames may belong to another client's grid. Only compare
    // our measurement with our previous fit, never with that remote grid.
    const sameSize = previousLocalGrid?.cols === cols && previousLocalGrid.rows === rows
    const report = this._lastReport
    const sameMetric =
      report !== null &&
      report.xpixel === cols * metrics.deviceCellWidth &&
      report.ypixel === rows * metrics.deviceCellHeight
    if (sameViewport && sameSize && sameMetric) return
    this.lastFitGeometry = { width: usable.width, height: usable.height }
    if (!sameSize || !sameMetric) {
      this.cols = cols
      this.rows = rows
      if (this.session) this._scheduleResizeReport()
    }
  }

  /** The prediction's pending animation frame, if a keystroke scheduled
   *  one and no frame has run since (nocx-2v80t.3.55). */
  private _promptMeasureFrame: number | null = null
  /** The text and width the last prediction measurement answered: a
   *  keystroke that leaves both unchanged has nothing new to measure
   *  (nocx-2v80t.3.55). */
  private _promptMeasuredKey: { text: string; width: number } | null = null

  /** The pane content area is stable across prompt and running ownership:
   * add the in-flow composer back before reserving the common running header
   * (ADR-3kqrem7v). Overlay Ask does not change this rectangle. */
  private _terminalAreaPx(area: HTMLElement): number {
    const outer = (el: HTMLElement | null | undefined): number => {
      if (!el || !el.isConnected || el.hidden) return 0
      const box = el.getBoundingClientRect().height
      if (box <= 0) return 0
      const cs = getComputedStyle(el)
      const margin = parseFloat(cs.marginTop) + parseFloat(cs.marginBottom)
      return box + (Number.isFinite(margin) ? margin : 0)
    }
    const composer = this.editor?.root
    const inFlow = composer && composer.dataset.placement !== 'overlay' ? composer : null
    return this._areaHeightPx(area) + outer(inFlow)
  }

  /** The scroller's laid-out height in the FRACTIONAL CSS pixels the browser
   *  lays out in. `clientHeight` rounds to a whole pixel, and the composer's
   *  box is fractional: adding a rounded scroller to a fractional composer
   *  gives a number a fraction different from the same sum taken before the
   *  composer hid, so the prompt's fit could be a row taller than the running
   *  box that has to display it, and the last row was clipped
   *  (nocx-3an1s.1.4). jsdom computes no layout and answers a zero rect, so
   *  the named `clientHeight` stands there — the seam every unit test mocks. */
  private _areaHeightPx(area: HTMLElement): number {
    const rect = area.getBoundingClientRect().height
    return rect > 0 ? rect : area.clientHeight
  }

  /** ADR-3kqrem7v: the desired grid depends on the pane, not its current
   * presentation or DOM seat. Prompt prediction reserves the same header,
   * so submitting cannot resize a program after its bytes are delivered. */
  private _gridHeight(area: HTMLElement | undefined, viewport: ContentViewport): number {
    const measured = area !== undefined && this._areaHeightPx(area) > 0
    const scroller = measured && area !== undefined ? this._areaHeightPx(area) : viewport.height
    const sb = this.scrollback
    if (!sb) return scroller
    // ONE BOX, ONE EXPRESSION, EVERY MODE (ADR-92zzg2y2). The scroller plus
    // the in-flow composer is the pane the terminal may occupy (the composer is
    // hidden in the alternate screen and its pixels are back in the scroller,
    // so the sum is the same on both sides of a switch). The one header a
    // structured session reserves comes off it — at the prompt too, so a
    // submit cannot resize the program — and the rows are floored ONCE, in
    // integers, so the box that is drawn and the grid the pty is told cannot
    // disagree by a row. No mode branch: a presentation change never changes
    // this number.
    const total = Math.max(
      0,
      (measured && area !== undefined ? this._terminalAreaPx(area) : scroller) -
        sb.reservedHeaderHeightPx,
    )
    const cell = this.liveCellMetrics()?.cellHeight ?? 0
    return cell > 0 ? gridRows(total, cell) * cell : total
  }

  /**
   * The typing-driven prediction, scheduled (nocx-2v80t.3.55): at most
   * one measurement per animation frame, however fast the person types.
   * The frame reads the text AT FIRE TIME, so a burst of keystrokes is
   * one question about the text they left behind.
   */
  private _schedulePromptPrediction(): void {
    if (this._promptMeasureFrame !== null) return
    this._promptMeasureFrame = requestAnimationFrame(() => {
      this._promptMeasureFrame = null
      this._measurePromptPrediction(this.editor?.getDoc() ?? '')
    })
  }

  /**
   * A submit flushes the pending frame synchronously (nocx-2v80t.3.55):
   * Enter is the last moment that is both inside the person's keystroke
   * and before any byte of the command can move, so the height the
   * command will run at is committed here rather than a frame later — a
   * frame later the block is already open and the echo is on the grid.
   * `doc` is the line being submitted, not the editor's text: the
   * handoff emptied the composer before this call.
   */
  private _flushPromptPrediction(doc: string): void {
    if (this._promptMeasureFrame === null) return
    cancelAnimationFrame(this._promptMeasureFrame)
    this._promptMeasureFrame = null
    this._measurePromptPrediction(doc)
  }

  /**
   * The size a submitted command will run at, APPLIED before its bytes go out
   * (nocx-evj4b.1.9).
   *
   * The prompt prediction measures that height at the Enter (nocx-2v80t.3.50),
   * but its report rides the settle timer: the submit's own attempt round trip
   * can put the bytes on the wire first. Then the command starts at the
   * prompt's grid, which is a row or two taller — a full-screen program draws
   * for it, and the resize that follows scrolls the program's first rows off
   * the top of the screen. `top`'s summary left the live grid and landed in the
   * block's body this way, on a loaded runner, in `e2e/top-split.spec.ts`.
   *
   * The receipt is SHARED with the debounced report, not re-sent: a size the
   * backend already applied answers at once, and an identical report still on
   * its way answers when it lands. Both failures fail OPEN — a command
   * swallowed because a size could not be confirmed is worse than one that
   * runs at the size the pty already has.
   */
  private async awaitSubmitGeometry(): Promise<void> {
    const session = this.session
    if (session === null) return
    const receipt = session.resizeApplied(this._reportedSize())
    let stalled: ReturnType<typeof setTimeout> | undefined
    const deadline = new Promise<void>((resolve) => {
      stalled = setTimeout(resolve, SUBMIT_GRID_DEADLINE_MS)
    })
    try {
      const outcome = await Promise.race([receipt, deadline])
      if (outcome !== 'applied') {
        log.warn(
          'nocx: the grid a submitted command will run at did not apply; its bytes go out at the pty size',
          {
            pane: this.pane.paneId,
            outcome,
          },
        )
      }
    } catch (err) {
      log.warn('nocx: the grid a submitted command will run at could not be confirmed', {
        pane: this.pane.paneId,
        error: err instanceof Error ? err.message : String(err),
      })
    } finally {
      clearTimeout(stalled)
    }
  }

  /** Refit the pane rectangle once per delivered prompt measurement. Text
   * changes do not change chrome height (ADR-3kqrem7v). */
  private _measurePromptPrediction(text: string): void {
    const sb = this.scrollback
    if (!sb || sb.mode !== 'idle') return
    const width = sb.scrollbackInner.clientWidth
    const key = this._promptMeasuredKey
    if (key !== null && key.text === text && key.width === width) return
    this._promptMeasuredKey = { text, width }
    const v = this._latestViewport
    if (!v) return
    this.fitUsableViewport(this.usableViewport(v))
  }

  /**
   * THE CONTENT BOX THE GRID IS FITTED TO — one expression, every mode
   * (ADR-92zzg2y2).
   *
   * Width: the scroller's content box less the one-cell gutter on each side.
   * The gutter is read from the stylesheet rather than measured off the live
   * region: measured, it lags — the running live region lives inside the
   * block, whose width is written from the scroller's on the next sizing pass,
   * so a pane that had just changed size was fitted against the OLD box for a
   * frame, and the size report that followed the real box looked like a resize
   * caused by whatever landed in between. The scroller's clientWidth is the
   * pane's own content box and moves with the pane; the gutter is the one
   * declared number every row of the ledger pays.
   *
   * Height: `_gridHeight`, which is the scroller plus the in-flow composer
   * less the one reserved header, floored to whole rows. The alternate screen
   * is not an exception: the composer's pixels are back in the scroller there
   * and the running header is the same one, so both sides of a switch produce
   * this same number.
   *
   * Zero before first layout — the delivered box is the better guess then, and
   * the next viewport delivery corrects it. Each axis falls back on its own:
   * jsdom reports 0 for both, a real pane mid-layout can report one.
   */
  private usableViewport(viewport: ContentViewport): ContentViewport {
    // The gutter uses the same cell as the fit. Publish the measured metric
    // before reading it: the controller's constructor runs before this.scrollback
    // is assigned, so its initial probe cannot yet measure the terminal font.
    // Waiting for the first frame opens at the UI font's 1ch fallback instead.
    this.scrollback?.cellMetricsChanged()
    const area = this.scrollback?.scrollbackArea
    const outer = area && area.clientWidth > 0 ? area.clientWidth : viewport.width
    const gutter =
      area === undefined
        ? 0
        : parseFloat(getComputedStyle(area).getPropertyValue('--pane-inline-padding')) || 0
    const width = Math.max(0, outer - 2 * gutter)
    const height = this._gridHeight(area, viewport)
    return { ...viewport, width, height }
  }

  /**
   * Focus whichever surface owns input right now.
   *
   * At the prompt that is the editor, and the grid is deliberately read-only
   * while the editor is up (`setReadOnly(true)` on the lifecycle change). So
   * focusing the terminal input unconditionally parked the caret in a widget that
   * drops every keystroke — and neither focus-bounce path rescues it, because
   * both stand down when the focus is already inside the terminal input surface,
   * which is where an unconditional focus of the read-only grid would put it.
   *
   * This is why a freshly created tab typed fine and a tab you switched back to
   * did not: the new tab's `editor.show()` focuses its own textarea, while
   * `PaneManager.activate()` ends with `tab.focus()` and took that focus away
   * again on every return.
   */
  focus(): void {
    if (this.editor?.isVisible) {
      this.editor.focus()
      return
    }
    // Through the ONE method that decides who owns input, never a second
    // focus call: the editor and terminal input are distinct keyboard owners,
    // and only this method chooses between them (AD-8).
    this.takeKeyboardToGrid()
  }

  /** Font work needs a visible measuring surface, just like retained paint.
   *  Keep the invalidation, not a frame callback, while the pane is hidden. */
  private _refreshFontMetrics(): void {
    if (this._disposed) return
    this._fontRefreshPending = true
    if (!this._active || this._fontRefreshFrame !== 0) return
    this._fontRefreshFrame = requestAnimationFrame(() => {
      this._fontRefreshFrame = 0
      if (this._disposed || !this._active) return
      this._fontRefreshPending = false
      const sb = this.scrollback
      sb?.cellMetricsChanged()
      const fit = this._cellFit
      if (sb && fit?.begin()) {
        repaintStoredRows(sb.scrollbackInner, {
          metric: metricOf(fit),
          palette: fromITheme(getCurrentTheme()),
          warm: (candidates) => fit.warm(candidates),
        })
      }
      this._liveHistory?.fontMetricsChanged()
      const current = this._cellModel?.current()
      if (current) this._paintFrame(current)
    })
  }

  /**
   * Visibility belongs to BasePaneContent, not keyboard focus: an unfocused
   * split still paints. Hidden panes keep accepting state without painting,
   * and apply at most one frame per animation frame (nocx-07ymy); showing one
   * applies the frame it is holding and schedules that through the paint batch.
   */
  setVisible(visible: boolean): void {
    const wasVisible = this._active
    super.setVisible(visible)
    if (visible !== wasVisible && !this._disposed) this.session?.setVisible(visible)
    const sb = this.scrollback
    if (visible && !wasVisible && sb && !this._disposed) {
      sb.settleAround(() => {
        sb.blockManager.setVisible(true)
        sb.scrollToBottomIfFollowing()
      })
    } else {
      sb?.blockManager.setVisible(visible)
    }
    if (visible && this._fontRefreshPending) this._refreshFontMetrics()
    if (!visible) {
      if (this._fontRefreshFrame !== 0) {
        cancelAnimationFrame(this._fontRefreshFrame)
        this._fontRefreshFrame = 0
      }
      if (this._paintFrameHandle !== 0) {
        cancelAnimationFrame(this._paintFrameHandle)
        this._paintFrameHandle = 0
      }
      this._pendingPaint = null
    }
    if (visible) {
      // The held frame first: it is the newest the runtime sent, the model
      // below is what the paint reads, and a program at rest publishes
      // nothing more for the pane to catch up on.
      this._applyHeldHiddenFrame()
      this._releaseHiddenFrames()
      const current = this._cellModel?.current()
      if (current) this._paintFrame(current)
    }
    // The pane coming back to the front is when the facts behind the model
    // chip can have changed: an endpoint is created, a role assigned and a
    // default set on the SETTINGS pane, which is a different pane — so the
    // person cannot see this chip while they do it, and this is the moment
    // it must catch up. Only while Enter goes to the assistant — a Run pane
    // has no chip to refresh, and pays no call for one.
    //
    // The show alone is not enough, and a flake proved it
    // (nocx-1ebrs.66.1.28): a write can still be IN FLIGHT when the person
    // is back, the read issued here then answers with the pair from before
    // it, and nothing asks again — so the chip goes on naming a model that
    // will not answer. A write made by this renderer therefore announces its
    // own landing (ai-config.ts), which closes that window without a poll;
    // the show stays for the writes this renderer does not make — another
    // client, a restored profile.
    if (visible) this.refreshReadinessIfShown()
    // The mark affordance is portaled to body, so pane CSS cannot hide it.
    // Reconcile on return from the current selection; hide immediately when
    // this pane leaves the front.
    if (visible) this.reconcileGrantPresentation()
    else {
      // Tab changes hide rather than unmount this pane, and closing means
      // here what it means to the key and the ×: one decision, made in
      // `_putSummonAway` — a running command keeps its chat behind its chip,
      // a finished one seats it — rather than a second branch that can drift
      // from it (ALX-3364).
      if (this._summoned) this._putSummonAway()
      else if (!this._summonHidden || !this.hasRunningCommand()) this._endSummonAndSeatAnswers()
      this.markAffordance?.hide()
      this.grantController?.setVisible(false)
      this.scrollback?.blockManager.closeOverflowMenus()
    }
    // The pane's past, drawn the first time somebody looks at it
    // (nocx-m3fqk). On first SHOW rather than at boot: eight panes at fifty
    // blocks is four hundred blocks of DOM before the first frame, and a pane
    // nobody has opened has not been read.
    if (visible) void this.restorePast()
  }

  /**
   * Ask again about the chip's facts, but only where there is a chip: the
   * pane is in front and Enter goes to the assistant. The two seams that
   * call it — the pane coming to the front, and a configuration write
   * landing while it already is (nocx-1ebrs.66.1.28) — share this one rule,
   * so a Run pane pays no readiness call at either.
   *
   * `afterPending` belongs to the write and never to the show: a read issued
   * before the write is what the dispatcher merges the new one into, so the
   * write's read waits it out first (ALX-2623).
   */
  private refreshReadinessIfShown({ afterPending = false }: { afterPending?: boolean } = {}): void {
    if (!this._active) return
    if (this.inputTargets?.active().id !== this.agentTarget?.id) return
    this.refreshReadiness({ afterPending })
  }

  /**
   * Ask the readiness store for fresh facts, fire and forget.
   *
   * A failed read costs the refresh and never the chip: the store keeps the
   * last fact, so the composer goes on naming the model it last knew rather
   * than blanking on a dropped socket. The failure is a log line and not a
   * toast on purpose — nothing the person did has been refused, and the ask
   * path raises its own visible refusal when a question actually fails.
   */
  private refreshReadiness({ afterPending = false }: { afterPending?: boolean } = {}): void {
    const readiness = this.readiness
    if (!readiness) return
    const refresh = afterPending ? readiness.refreshAfterPending() : readiness.refresh()
    void refresh.catch((err: unknown) => {
      log.warn('nocx: the assistant readiness could not be read', {
        error: err instanceof Error ? err.message : String(err),
      })
    })
  }

  /**
   * The document selection when it belongs to this pane's scrollback rather
   * than to the editor — the only case worth holding across a transaction
   * that will overwrite it. Null whenever there is nothing to protect.
   *
   * THE RANGE OBJECT, not a copy of it, plus its boundary points. Re-asserting
   * is `setStart`/`setEnd` on that same object, the way the ownership claim in
   * onSelectionChange already does it: a clone is a different Range, and the
   * surfaces downstream measure the one the selection actually holds.
   */
  private heldScrollbackRange(): HeldRange | null {
    const selection = window.getSelection()
    if (!selection || selection.isCollapsed || selection.rangeCount === 0) return null
    const range = selection.getRangeAt(0)
    const inner = this.scrollback?.scrollbackInner
    if (!inner || !inner.contains(range.commonAncestorContainer)) return null
    return {
      range,
      startNode: range.startContainer,
      startOffset: range.startOffset,
      endNode: range.endContainer,
      endOffset: range.endOffset,
    }
  }

  /** Put back what heldScrollbackRange held, if the swap moved it. */
  private restoreScrollbackRange(held: HeldRange | null): void {
    if (!held) return
    const selection = window.getSelection()
    if (!selection) return
    const current = selection.rangeCount > 0 ? selection.getRangeAt(0) : null
    if (
      current !== null &&
      current.startContainer === held.startNode &&
      current.startOffset === held.startOffset &&
      current.endContainer === held.endNode &&
      current.endOffset === held.endOffset
    )
      return
    held.range.setStart(held.startNode, held.startOffset)
    held.range.setEnd(held.endNode, held.endOffset)
    selection.removeAllRanges()
    selection.addRange(held.range)
  }

  /** Whether the active input target can consume marks on its next submit. */
  private grantsAvailable(): boolean {
    return this.inputTargets?.active().routesToShell === false
  }

  /**
   * Reconcile every grant manifestation from the one active-target
   * capability. GrantController owns stored-mark projection; the affordance
   * is re-evaluated on entry so a selection made in Run needs no new event.
   */
  private reconcileGrantPresentation(): void {
    const available = this._active && this.grantsAvailable()
    this.grantController?.setVisible(available)
    // A block menu builds its items from this same capability when it opens,
    // so one left open across a target change goes on offering the actions of
    // the target it was opened under. Closed here rather than only on pane
    // hide, because setActive is also called with nobody clicking — ask entry
    // mints its own switch, and a restore replays one.
    this.scrollback?.blockManager.closeOverflowMenus()
    if (!available) {
      this.markAffordance?.hide()
      return
    }
    // The full claim, not a projection of it: after the flip the scrollback
    // genuinely owns this selection, exactly as it would have if the person
    // had dragged it in Ask, and the offer has to survive CodeMirror's
    // restore the same way (nocx-45vkz).
    this.onSelectionChange()
  }

  /**
   * The ONE writer in this pane for model chips that depend on which target
   * Enter reaches. A target that routes to the shell has no answering model.
   */
  private renderTargetChips(): void {
    if (!this.editor) return
    this.editor.setModelChip(
      this.grantsAvailable() ? modelChipState(this.readiness?.status ?? null) : null,
      this.assistantChatActive || this.readiness?.status?.answering.chatActive === true,
      this.assistantChatChange !== null || this._liveAnswer !== null,
    )
    // THE SAME ONE WRITER, so the composer's send control follows the turn the
    // way the block's own header does (ALX-3359): while a turn is being
    // answered it is Stop, and when the turn ends it is a send control again.
    this.editor.setAnswerRunning(this._liveAnswer !== null)
  }

  /** One shot. A pane is shown many times — every tab switch — and its past
   *  is drawn once; the guard is set before the first await so two switches
   *  in the same turn cannot both start. */
  private _pastRestored = false
  /** Guards the window between asking and answering: a tab switched away and
   *  back while the read is in flight must not start a second one. */
  private _pastRestoring = false
  /** A retry that arrived while a read was in flight. Without it the window
   *  is small but real: a reconnect report landing between "asked" and "the
   *  ask failed" would be dropped, and the pane would wait for another
   *  reconnect that may never come. */
  private _pastRetryPending = false

  /**
   * Draw the blocks this pane's ledger holds.
   *
   * The blocks are restored records, not live blocks. Their boundary depends
   * on the session handle: a reclaimed handle names the same live shell that
   * produced them, while a fresh open starts a new shell (ADR-0019 §3).
   *
   * A failure costs the past and never the pane. The store being unreachable
   * is reported once, by the surface that already reports a degraded history,
   * rather than by fifty silent empty blocks.
   */
  private async restorePast(): Promise<void> {
    if (this._pastRestored) return
    if (this._pastRestoring) {
      this._pastRetryPending = true
      return
    }
    // The first setVisible(true) arrives while the pane is still being built
    // and there is no scrollback to draw into — so this is a "not yet", never
    // a "done". Spending the one shot here cost the pane its whole past, and
    // no unit test saw it: a test shows a pane that is already mounted, and
    // the real activation does not.
    //
    // "Not yet" needs a "later", and mount() is it: on a restored pane the
    // show ALWAYS lands here first and no second show ever arrives, so
    // leaving the retry to the next setVisible(true) meant the read was never
    // issued (nocx-8won8).
    if (!this.scrollback) return
    this._pastRestoring = true
    const manager = this.scrollback.blockManager
    const running = manager.runningBlock
    if (running?.attemptId) void this._ensureBlockRows(running.attemptId, running)
    const noticeRevision = this._noticeRevision
    let blocks
    try {
      blocks = await blocksForPane(this.client, this.pane.paneId)
    } catch (err) {
      // THE STORE COULD NOT BE ASKED, which is not "there was nothing".
      // A reconnect is ordinary (AD-9) and a restore that raced one used to
      // leave the pane showing an empty past for the rest of the session.
      // The attempt is not spent, and the reconnect below runs it again.
      this._pastRestoring = false
      log.warn('nocx: the pane blocks could not be read', {
        error: err instanceof Error ? err.message : String(err),
      })
      if (this._pastRetryPending) {
        this._pastRetryPending = false
        void this.restorePast()
      }
      return
    }
    this._pastRetryPending = false
    this._pastRestored = true
    // THE THIRD STATE, said before the blocks are drawn (nocx-k6p18.5). Some
    // of these rows may be neither running nor finished: their session was
    // carried over from a previous coordinator and nobody could be asked
    // whether it still exists. The blocks themselves claim nothing — no
    // outcome chip, no spinner — and this is where the reason is said, once
    // for the pane rather than once per block. A page with none of them
    // raises nothing: mountUnreconciledNotice answers null, and the decision
    // lives there so this side is not a second reader of it.
    this._showUnreconciledNotice(blocks)
    if (blocks.length === 0) {
      this._pastRestoring = false
      return
    }
    const snapshot = fromITheme(getCurrentTheme())
    // Every block's body AND its causal flow, in the one round trip pair the
    // body already cost (restore-client restoredBody). Both are needed
    // before anything is drawn, because the relation decides WHERE a block
    // goes and a block cannot be placed while the page is still arriving.
    // One DOM scan for the whole page: a block already mounted in this pane —
    // a live attempt or an ask turn sitting in the scrollback or the summoned
    // overlay — keeps ownership of its entry through the restore
    // (nocx-57z6q, nocx-q2kwj). Membership is then O(1) per entry.
    const mounted = new Set<string>()
    const mountedRoot = this._paneTarget ?? this.scrollback.scrollbackInner
    for (const el of mountedRoot.querySelectorAll<HTMLElement>('.cmd-block[data-entry-id]')) {
      const entryId = el.dataset.entryId
      if (entryId !== undefined) mounted.add(entryId)
    }
    const bodies = new Map<string, Awaited<ReturnType<typeof restoredBody>>>()
    for (const b of blocks) {
      if (mounted.has(b.entryId) || manager.blockForAttempt(b.entryId) !== null) continue
      // What the entry HAS decides what it is: a terminal body is a
      // command, a text-only body is an assistant turn (nocx-4em1z). One
      // read answers both — the fetch already had to ask for the artifact
      // list.
      bodies.set(b.entryId, await restoredBody(this.client, b.entryId))
    }
    // The turn's prose lives in its text children (ADR-0040). Finish these
    // reads too before deciding which entries belong in the restored page.
    const childBody = new Map<string, string | null>()
    for (const body of bodies.values()) {
      for (const cause of body.caused) {
        if (cause.kind === 'text' && !childBody.has(cause.entryId)) {
          childBody.set(cause.entryId, await answerTextForEntry(this.client, cause.entryId))
        }
      }
    }
    // A ledger read can overlap a command that this pane has already
    // projected from its lifecycle. Select the historical entries after
    // the last await, so the same page feeds both top-level and turn
    // placement and the live block keeps ownership through the mount.
    const past = blocks.filter((block) => {
      const live = manager.blockForAttempt(block.entryId)
      if (live !== null || mounted.has(block.entryId)) {
        if (live !== null) void this._ensureBlockRows(block.entryId, live)
        return false
      }
      return bodies.has(block.entryId)
    })
    // The arrangement is the LEDGER's (nocx-h1l4o): a turn is followed by
    // the blocks it caused, in the causal order it assigned. A missing,
    // unreadable or dangling relation lands on plain ledger order with the
    // command drawn as an independent agent block — arrangedByCause is the
    // one place that decides it, and it never guesses a parent.
    const arranged = arrangedByCause(past, (id) => bodies.get(id)?.caused ?? [])
    const els: HTMLElement[] = []
    const page = new Map(past.map((b) => [b.entryId, b]))
    const container = (): HTMLElement =>
      this.scrollback?.scrollbackInner ?? document.createElement('div')
    const nextId = (): number => this.scrollback!.blockManager.nextRestoredId()
    const snapshotStore = this.scrollback.snapshotStore
    const paintRows = (el: HTMLElement, entryId: string): HTMLElement => {
      const rows = bodies.get(entryId)?.rows
      this._registerRestoredBlock(entryId, el, rows)
      if (rows) this.scrollback!.blockManager.paintStoredRows(el, rows)
      return el
    }
    /** One page row as the facts a restored block is built from. */
    const factsOf = (b: (typeof blocks)[number]) => ({
      command: b.command,
      cwd: b.cwd,
      // The host the command ran on, not the one the pane is on now: a
      // block keeps saying where it ran (design §7).
      location: b.host,
      startedAt: b.startedAt,
      durationMs: b.durationMs,
      exitCode: b.exitCode,
      status: b.status,
      body: bodies.get(b.entryId)?.body ?? null,
      rows: bodies.get(b.entryId)?.rows,
      kind: bodies.get(b.entryId)?.kind ?? ('command' as const),
      entryId: b.entryId,
      // Who ran it, carried from the entry's OWN source column
      // (nocx-dc2fr; restore-client maps entries.source to the display
      // author). The block's badge is painted from this, so a command the
      // assistant ran still says so after a restart.
      author: b.author,
    })
    // A block a TURN placed is not also drawn at its own row: the turn
    // consumed it, and drawing it twice would be the relation costing the
    // page a duplicate instead of a placement.
    const placed = new Set<string>()
    for (const b of arranged) {
      if (placed.has(b.entryId)) continue
      placed.add(b.entryId)
      const restored = bodies.get(b.entryId)
      if ((restored?.kind ?? 'command') !== 'ask') {
        els.push(
          paintRows(
            restoredBlock(
              { ...factsOf(b), id: nextId() },
              snapshot,
              container,
              () => {},
              snapshotStore,
              this.runningActions,
            ),
            b.entryId,
          ),
        )
        continue
      }
      // A TURN CARRIES THE BLOCKS IT CAUSED (ADR-0040), and the restore
      // draws exactly that: one turn block whose `.cmd-children` hold the
      // causal sequence — prose, tool calls, commands — in the seats the
      // ledger stored, through the SAME builders the live path ends at.
      els.push(
        ...restoredTurn(
          {
            ...factsOf(b),
            proseEvicted: restored?.proseEvicted ?? false,
            model: restored?.runFacts?.model,
            usage: restored?.runFacts?.usage,
            causes: restored?.caused ?? [],
          },
          snapshot,
          nextId,
          container,
          () => {},
          snapshotStore,
          (cause) => {
            // A TEXT child is drawn as the prose block it was, with its own
            // body — or, when retention took it, as an empty block: the
            // run's notice is the turn's, said once (proseEvicted above).
            if (cause.kind === 'text') {
              // THE PERSON'S OWN WORDS: a text child whose source is the person
              // is the message they sent into the turn, drawn as the same kit
              // line the live block drew (nocx-a62cl.6.4).
              if (cause.source === 'user') {
                return restoredPersonMessage(cause, childBody.get(cause.entryId) ?? null).root
              }
              return restoredBlock(
                {
                  ...factsOf(b),
                  id: nextId(),
                  command: '',
                  cwd: '',
                  location: '',
                  kind: 'text',
                  body: childBody.get(cause.entryId) ?? null,
                  entryId: cause.entryId,
                  // A run of the assistant's prose is the assistant's —
                  // the child's own source says so (nocx-dc2fr).
                  author: cause.source === 'assistant' ? 'agent' : 'shell',
                  status: 'success',
                  durationMs: null,
                  exitCode: null,
                },
                snapshot,
                container,
                () => {},
                snapshotStore,
                this.runningActions,
                // A text child owns its single text/plain artifact; it must
                // never borrow the enclosing turn's assembled answer.
                (entryId) => answerTextForEntry(this.client, entryId),
              )
            }
            // An ACTION child is a tool line — a header naming what was
            // called and with what, never a top-level block — EXCEPT one
            // that opened a block: the command block it opened IS the
            // account of that call (ADR-0040), exactly as the live flow
            // draws it, so a restored turn must not restate it.
            if (cause.kind === 'action') {
              if (cause.opensBlock) return null
              const toolEl = restoredBlock(
                {
                  ...factsOf(b),
                  id: nextId(),
                  command: toolCallTitle(
                    {
                      tool: cause.intent ?? '',
                      args: cause.args ?? {},
                      resource: cause.resource ?? undefined,
                    },
                    { sessionName: this.hooks.sessionName },
                  ),
                  cwd: '',
                  kind: 'tool',
                  body: null,
                  entryId: cause.entryId,
                  // The assistant's call is the assistant's — the child's
                  // own source says so (nocx-dc2fr).
                  author: cause.source === 'assistant' ? 'agent' : 'shell',
                  status: 'settled',
                  durationMs: null,
                  exitCode: null,
                },
                snapshot,
                container,
                () => {},
                snapshotStore,
                this.runningActions,
              )
              toolEl.dataset.tool = cause.intent ?? ''
              if (cause.effect) toolEl.dataset.effect = cause.effect
              const summary = cause.summary ?? undefined
              if (this.hooks.onInspectStep) {
                enableToolInspection(
                  toolEl,
                  cause.args ?? {},
                  () => toolResultForEntry(this.client, cause.entryId),
                  this._inspectAgentStep,
                )
              }
              drawToolSummary(toolEl, summary?.outcome ?? 'unknown', summary)
              return toolEl
            }
            // A block the turn RAN (or a person's, if the ledger
            // mis-seated): it is already a page row, drawn where the turn
            // holds it.
            const caused = page.get(cause.entryId)
            if (!caused || placed.has(cause.entryId)) return null
            placed.add(cause.entryId)
            const facts = factsOf(caused)
            const command = paintRows(
              restoredBlock(
                { ...facts, id: nextId() },
                snapshot,
                container,
                () => {},
                snapshotStore,
                this.runningActions,
              ),
              caused.entryId,
            )
            if (cause.source === 'assistant' && this.hooks.onInspectStep) {
              placeCommandStep(
                command,
                stepTrigger(
                  {
                    kind: 'command',
                    owner: command,
                    title: () => t('stepInspector.command', 'Command'),
                    facts: () => ({
                      outcome:
                        facts.status === 'unreconciled' || facts.status === 'entered'
                          ? 'unknown'
                          : facts.status,
                      startedAt: facts.startedAt,
                      durationMs: facts.durationMs,
                      exitCode: facts.exitCode,
                      payload: blockCommandText(command),
                    }),
                    read: async () => {
                      const result = await blockRowsForEntry(this.client, cause.entryId)
                      if (result.kind === 'rows') {
                        return {
                          kind: 'text',
                          body: result.rows.lines.length ? storedBlockRowsText(result.rows) : '',
                          truncated: result.rows.truncated,
                        }
                      }
                      return result.kind === 'absent'
                        ? { kind: 'unavailable', truncated: null }
                        : { kind: 'unreadable' }
                    },
                  },
                  this._inspectAgentStep,
                  '',
                ),
                (mutate) => {
                  if (this.scrollback) this.scrollback.holdReaderPlace(mutate)
                  else mutate()
                },
              )
            }
            return command
          },
          this.runningActions,
          (entryId) => answerTextForTurn(this.client, entryId),
        ),
      )
    }
    this.scrollback.restorePast(els, {
      // A reclaimed handle proves the shell that produced these blocks is
      // still the shell below them. Only a newly opened shell needs the
      // previous-session boundary.
      previousSession: this.session === null || this.session.recovered === null,
    })
    this._pastRestoring = false
    // A reconciliation may have arrived while the original page was drawing.
    // Its fresh rows can only settle the blocks once they have been mounted.
    if (noticeRevision !== this._noticeRevision) void this._refreshReconciledBlocks()
    this._installLazyRows()
    // The past is drawn at its reserve height with the ill-fitting pages
    // empty; the one that is on screen is asked for at the next frame, not at
    // restore time for every block (ADR-y45sp41c).
    if (typeof requestAnimationFrame === 'function') {
      requestAnimationFrame(() => this._loadVisibleBlockRows())
    } else {
      this._loadVisibleBlockRows()
    }
  }

  // ── Capability rail (nocx-4t37.2) ─────────────────────────────────────
  // The pane-level rail above the pending command: one chip stating what is
  // true right now (native input / command blocks / enhanced input), one
  // popover of actions opened from it. The rail is NOT tab chrome — the
  // capability changes several times INSIDE one tab (ssh from inside ssh,
  // docker exec, sudo, a TUI), and it matters exactly where Enter is about
  // to be pressed.

  /** Derive the three axes, resolve authorisation + eligibility, and
   *  update the editor's recovery chip (nocx-atyf.2). The shell state is
   *  the KERNEL's word (ADR-0024 §6, the projection bead nocx-u7uh.7): a
   *  live authenticated domain is 'integrated', Native is 'unsupported', a
   *  lost or desynchronized domain is 'lost'. The input presentation is a
   *  presentation fact — what the user sees. Nothing stream-derived reaches
   *  either axis. */
  private _updateCapability(): void {
    const shellState: ShellState = shellStateFromLifecycle(
      this.lifecycle.state,
      this.lifecycle.domainStack,
    )
    const presentation: InputPresentation = this.editor?.isVisible ? 'editor' : 'terminal'
    // The open-ack integration decline is still worth the tab's warning
    // mark: it is the backend's own fact about this session, not a
    // stream-derived claim.
    const degraded = isDegraded(this._integration)
    const label =
      integrationMessage(this._integration, this._recording().outputRecording())?.title ?? ''
    if (
      shellState === this._shellState &&
      presentation === this._presentation &&
      degraded === this._degraded &&
      label === this._degradedLabel
    )
      return
    this._shellState = shellState
    this._presentation = presentation
    this._degraded = degraded
    this._degradedLabel = label
    // The mark carries the reason's own wording (nocx-5uu5): one table
    // decides what a reason is called, and every surface that shows one —
    // this mark, the card, the details dialog — reads it. The label is part
    // of the dedupe above, because conventional → lost changes what the
    // mark means without changing whether it is showing.
    this._publishTabMark()
    this._renderRecovery()
  }

  /** Apply one published integration status (nocx-dvql / nocx-5uu5).
   *
   *  Two surfaces, and they are deliberately different in kind. The tab's
   *  mark is a STATE: it is on for exactly as long as the session stays
   *  degraded, so a user who looks at the strip an hour later still sees it.
   *  The card is an EVENT, raised once per session per reason and answered by
   *  the user or not at all — the only thing that outlives the session is the
   *  user pressing "Don't show again for this shell" (nocx-wfxz). Closing a
   *  card remembers nothing beyond this tab, because a card closed before the
   *  reader worked out what it meant has not been read.
   *
   *  A session that never asked for integration never receives a status at
   *  all, so neither surface has anything to draw: absence is how
   *  "conventional by design" is expressed, and there is nothing here that
   *  needs to special-case it. */
  /** The Stop this pane was told was held will not reach its command
   *  (nocx-zas0d, nocx-6vgu1).
   *
   *  The backend owns the block's completion outcome via `signalDelivery` on
   *  `lifecycle.changed`, so this notification never flips an outcome flag; it
   *  tells the person and keeps a warning refusal visible on the running block
   *  the notice names (its attempt), never on whatever holds the running slot
   *  now. */
  private _applySignalUndelivered(fact: SessionSignalUndelivered): void {
    // A delivered retry takes precedence over an earlier press's notice.
    if (this.lifecycle.attempt(fact.attempt)?.signalDelivery === 'delivered') return
    const notice = undeliveredNotice(fact)
    if (notice?.level === 'warning') {
      this.scrollback?.blockManager.setStopDelivery(fact.attempt, 'undelivered', notice.message)
    }
    if (notice) showToast(notice)
  }

  private _applyIntegration(fact: SessionIntegrationChanged): void {
    if (this._disposed) return
    // The session has exited (clean or lost): the tab is closing or marked
    // lost, and a fact that was already in flight when the session died —
    // the last status the backend emitted — must not re-open the capability
    // logic or clear the loss mark (nocx-ictcq).
    if (this._sessionExited) return
    this._integration = fact
    if (fact.status === 'starting') this._enteredIntegrationStartup = true
    this._updateCapability()
    this._syncPaneWaiting()
    this._releaseDeferredShellSubmissions()
    const degraded = isDegraded(fact)
    if (degraded) {
      this._showInitialRemoteGrid()
      this._settleDeferredShellSubmissions()
    }
    this._syncLifecycleOwnership()
    if (this._typedSSH !== null) this._applyTypeAhead(this._connectionCondition)
    if (!degraded) {
      // Recovered, or never failed. The card belongs to the state that
      // raised it and goes with it — and the terminal gets the space back,
      // so the live region is re-measured on the way out too.
      this._dropIntegrationNotice()
      return
    }
    this._maybeShowIntegrationNotice(fact)
  }

  private _applyToolSurface(fact: SessionToolSurfaceChanged): void {
    if (this._disposed || this._sessionExited) return
    this._toolSurface = fact
    if (fact.status === 'available') {
      this._dropToolSurfaceNotice()
      return
    }
    if (!this._paneTarget || this._toolSurfaceNoticeDispose) return
    this._toolSurfaceNoticeDispose = mountToolSurfaceNotice(this._paneTarget, {
      fact,
      onDismiss: () => this._dropToolSurfaceNotice(),
    })
    this.scheduleLiveResize()
  }

  private _dropToolSurfaceNotice(): void {
    if (!this._toolSurfaceNoticeDispose) return
    this._toolSurfaceNoticeDispose()
    this._toolSurfaceNoticeDispose = null
    this.scheduleLiveResize()
  }

  /** State the delivery failure the backend reported for this pane
   *  (nocx-1kejz.4).
   *
   *  ONE CARD, REWORDED. The backend emits the fact at most once per session,
   *  but a pane that reconnects opens a new session, so a host that refuses
   *  every copy produces one fact per attempt. Each lands here: the first
   *  mounts the card, the rest reword it — so the person reads the current
   *  cause once, not a column of them (the bound nocx-z5lnt set for repeated
   *  live-loss notices, applied to the same job).
   *
   *  A card this person closed stays closed for this binding. It is replayed on
   *  a reattach, and a dismissed card that came back would be the product
   *  treating its own replay as news.
   */
  private _applyPublishFailure(fact: SessionPublishFailed): void {
    if (this._disposed || this._sessionExited) return
    const reason: PublishFailureReason = fact.reason
    if (this._publishNotice) {
      this._publishNotice.update(reason)
      return
    }
    if (this._publishNoticeDismissed) return
    if (!this._paneTarget) return
    this._publishNotice = mountPublishNotice(this._paneTarget, reason, () => {
      this._publishNoticeDismissed = true
      this._dropPublishNotice()
    })
    this.scheduleLiveResize()
  }

  private _dropPublishNotice(): void {
    if (!this._publishNotice) return
    this._publishNotice.dispose()
    this._publishNotice = null
    this.scheduleLiveResize()
  }

  /** Where this pane reads the recording fact, with the honest fallback for
   *  a pane assembled without the seam: nothing known, so the card says
   *  nothing about recording rather than guessing. It is never a claim that
   *  nothing is kept — that is a different sentence and it would be wrong. */
  private _recording(): OutputRecordingSource {
    return this.hooks.outputRecording ?? RECORDING_UNKNOWN
  }

  /** Raise the third state's card for a restored page, when it has one
   *  (nocx-k6p18.5).
   *
   *  A page whose rows were all judged raises nothing, which is nearly every
   *  page: the notice exists for the tab whose host has not been reachable
   *  since the app restarted, and one that appeared otherwise would be noise
   *  on every tab. Any card from a previous restore goes first — a second
   *  read is a new answer, and a stale card would be describing blocks that
   *  have since been judged. */
  private _showUnreconciledNotice(
    rows: readonly { unreconciled: UnreconciledCause | null }[],
  ): void {
    this._dropUnreconciledNotice()
    const target = this._paneTarget
    if (!target) return
    this._unreconciledNoticeDispose = mountUnreconciledNotice(target, {
      rows,
      onDismiss: () => this._dropUnreconciledNotice(),
    })
    // The card takes its height off the top of the pane, so the scroller is
    // smaller than the grid fitted to it — the same re-measure the
    // integration card goes through, and for the same reason.
    if (this._unreconciledNoticeDispose) this.scheduleLiveResize()
  }

  private async _refreshReconciledBlocks(): Promise<void> {
    const revision = ++this._noticeRevision
    if (this._disposed || !this._pastRestored || this._pastRestoring || !this.scrollback) return
    const notice = this._unreconciledNoticeDispose
    try {
      const blocks = await blocksForPane(this.client, this.pane.paneId)
      if (revision !== this._noticeRevision || this._disposed || !this.scrollback) return
      const scrollback = this.scrollback
      scrollback.holdReaderPlace(() => {
        for (const { entryId, status, exitCode, durationMs } of blocks) {
          if (status === 'entered' || status === 'unreconciled') continue
          const mounted = this._blockIndex.get(entryId)?.element
          if (
            mounted?.dataset.restoredStatus !== 'unreconciled' &&
            mounted?.dataset.restoredStatus !== 'unknown'
          )
            continue
          scrollback.blockManager.completeRestoredBlock(entryId, status, exitCode, durationMs)
        }
      })
      if (notice && this._unreconciledNoticeDispose === notice) this._showUnreconciledNotice(blocks)
    } catch (err) {
      log.warn('nocx: restored command reconciliation could not be refreshed', {
        error: err instanceof Error ? err.message : String(err),
      })
    }
  }

  /** Take the third state's card down and give the pane back to the
   *  terminal. */
  private _dropUnreconciledNotice(): void {
    if (!this._unreconciledNoticeDispose) return
    this._unreconciledNoticeDispose()
    this._unreconciledNoticeDispose = null
    this.scheduleLiveResize()
  }

  /** Take the card down and give the pane back to the terminal. */
  private _dropIntegrationNotice(): void {
    if (!this._noticeDispose) return
    this._noticeDispose()
    this._noticeDispose = null
    this.scheduleLiveResize()
  }

  /** Take a human shell submit while the shell is still proving its
   *  integration state. Once a live prompt exists, the normal submit path
   *  opens the app-owned attempt before it writes paste+Enter. A settled
   *  conventional/lost outcome releases every held line, in order, through the
   *  ordinary raw terminal path instead.
   *
   *  'held', not a promise over the draft: an Enter is one command. Holding
   *  the draft across the whole startup interval meant a second Enter was
   *  swallowed as a duplicate of the first submission still in flight, and the
   *  third, fourth and fifth became more text in the same draft — so a shell
   *  that never integrates (a plain sh) ran ONE concatenated line at the
   *  degrade and never saw the rest (nocx-evj4b.1.6). The line is taken, the
   *  composer empties, and the next Enter is a new command. */
  private deferShellSubmissionUntilReady(
    plan: SubmitPlan,
    /** The bind this line was typed for, captured at the Enter (review round
     *  6). Every path below judges against THIS, never against whatever is
     *  bound now. */
    origin: BindIdentity,
    /** Whether the composer WAS the startup composer at the Enter
     *  (nocx-evj4b.1.8, P1): a line typed there is not yet the host's, and a
     *  startup that settles while its reference resolves cannot send it. */
    startupAtEnter = false,
  ): SubmitPlan | false | 'held' {
    if (!this._hasUsableSession) return false
    const target = this.inputTargets?.active()
    if (target === undefined || target.routesToShell !== true) return plan
    // THE BIND MOVED WHILE THE VERDICT WAS IN FLIGHT: the line belongs to the
    // session that is gone, so the verdict is dropped rather than delivered to
    // its replacement. Checked first, before the settle answers below, because
    // those answers are about the session that is bound NOW.
    if (!this._bindIsCurrent(origin)) return false
    // THE DRAFT MAY HAVE MOVED WHILE A REFERENCE RESOLVED OVER THE WIRE
    // (sequence 4), and this is asked BEFORE any queueing decision — the
    // bind-in-flight branch included (review round 7). A person who pressed
    // Ctrl-C while the verdict was in flight emptied the editor; the verdict
    // that lands during a rebind was queued first and only then judged stale,
    // and the replacement ran a command they had withdrawn. A line whose draft
    // is no longer the submitted one is their own withdrawal, whatever the
    // session is doing.
    if (this.editor !== null && this.editor.getDoc() !== plan.recordLine) return false
    // A REBIND IS IN FLIGHT (CI run 42658168728). The generation already moved
    // and the new handle does not exist yet, so writing now would go into the
    // dead shell the pane is about to replace — the command would be accepted
    // and produce no block. The line belongs to the session this bind is
    // producing: hold it, and _finishBind offers it when that session is here.
    if (this._bind.phase === 'opening') {
      this._deferredShellSubmissions.push({ plan, target, origin })
      return 'held'
    }
    // THE STARTUP ENDED WITHOUT A PROMPT WHILE THIS LINE RESOLVED (P1). The
    // line was typed into the startup composer, so no queue ever took it: it
    // is still the editor's draft. Delivering it now would write into a pty
    // that no prompt has proved ready (the .1.1 finding) — and the reference
    // resolution that just finished is not a readiness signal. The veto keeps
    // the person's text where they left it, reference intact, and the
    // composer on screen with it.
    if (
      startupAtEnter &&
      !this._awaitsFirstPrompt() &&
      this.lifecycle.state.kind !== 'prompt_ready'
    ) {
      this._keepRestoredShellDraft()
      return false
    }
    if (!this._awaitsFirstPrompt()) return plan
    if (this.lifecycle.state.kind === 'prompt_ready') return plan
    // THE QUEUE IS A PROMISE (owner, 2026-11-10; nocx-evj4b.1.8). `held` says
    // the line will be delivered when the prompt a live domain announces
    // arrives; the release below keeps that promise and the settle returns it
    // (into the editor) when the startup ends without one. A session that is
    // not awaiting a prompt never reaches here: with no integration it sends
    // through the ordinary path — there is no marker to wait for, and no
    // composer on screen to queue from.
    this._deferredShellSubmissions.push({ plan, target, origin })
    return 'held'
  }

  /** The startup interval the composer belongs to: from the session entering
   *  the axis at `starting` until its first authenticated prompt — or until
   *  startup settles some other way (conventional, lost, a domain that came
   *  and went).
   *
   *  `starting` alone is not that interval. The backend publishes
   *  `integrated` a few milliseconds BEFORE the lifecycle's first
   *  prompt_ready, and for that gap the lifecycle still reads native over an
   *  empty stack. Ending the interval at `integrated` took the composer off
   *  the screen and blurred it in that gap, so a keystroke typed into it
   *  reached <body> and was lost while the rest of the draft survived and was
   *  submitted at the prompt — CI typed `echo after-the-reconnect` and the
   *  shell ran `echo after-the-reconnec` (nocx-xn63t.6.27). The waiting card
   *  and the dropped grid keystroke still read `isAwaitingIntegration`
   *  alone: the grid IS live once integration is proven; only the composer
   *  the person was already typing into stays theirs until its prompt. */
  private _plainCandidateFailed(): boolean {
    const attempt = this._connectionStore.current()?.observation.attempt
    return attempt?.shown === 'plain' && attempt.candidate === 'failed'
  }

  private _awaitsFirstPrompt(): boolean {
    if (this._bind.phase === 'live' && this._plainCandidateFailed()) return false
    if (isAwaitingIntegration(this._integration, this._awaitsIntegration)) return true
    return (
      this._enteredIntegrationStartup &&
      this._integration?.status === 'integrated' &&
      this.lifecycle.state.kind === 'native' &&
      this.lifecycle.domainStack.length === 0 &&
      this.lifecycle.endedDomains === 0
    )
  }

  private _releaseDeferredShellSubmissions(): void {
    // THE CHAIN OWNS THE BIND IT STARTED ON (review round 10). It is the
    // object, not the accessors: an old chain that resumed after a rebind
    // would otherwise drain the REPLACEMENT's queue, and its `finally` would
    // clear the replacement's release flag (P1 of round 10 — reproduced with
    // the replacement's writes arriving C then B).
    const bind = this._bind
    if (bind.releasing) return
    if (!this._startupCanHold(bind)) return
    void this._drainDeferredShellSubmissions(bind)
  }

  /**
   * Whether the startup interval that justifies HOLDING a submit is over — or
   * can never begin.
   *
   * Two ways, and the second is the one review round 7 added. A settled
   * session is one whose prompt arrived (`prompt_ready`) or whose integration
   * answered (`degraded`). A session that never entered the integration axis
   * at all — a raw ssh pane, or a local one — is `native` with no fact and
   * `_awaitsIntegration` false: nothing will EVER settle it, because absence
   * is how "conventional by design" is expressed (integration/status.ts). A
   * command held across such a session's rebind was held forever; the bind's
   * own completion is its release, and this is what says so.
   */
  private _startupCanHold(bind: BindState = this._bind): boolean {
    // AN OPENING BIND RELEASES NOTHING (review round 9). Its object's verdict
    // is UNKNOWN until the bind produces a session and installs that
    // session's own flags; the attach callback arrives before those flags are
    // in, so a check made from there must not read them at all.
    if (bind.phase !== 'live') return false
    // THE QUEUE RELEASES AT THE PROMPT AND NOWHERE ELSE (owner, 2026-11-10;
    // nocx-evj4b.1.8). A `conventional`/`lost` verdict used to release it —
    // that is how a line reached a far pty that was still cooked, because the
    // verdict is the launcher's word about the shell, not the shell's own
    // readiness. A session that will never announce a prompt releases
    // nothing; what it held goes back to the composer (see
    // `_settleDeferredShellSubmissions`).
    return this.lifecycle.state.kind === 'prompt_ready'
  }

  /** Deliver the held lines ONE AT A TIME, in the order the person made them,
   *  through the same seam a committed line takes (submitFromComposer).
   *
   *  STRICTLY SEQUENTIAL, and that is the fix for the reorder (sequence 2):
   *  the next line is submitted only once the previous one's delivery has
   *  RESOLVED — written, or refused and written anyway on its fail-open path.
   *  Submitting them in parallel let a slow attempt (A) and a refused one (B)
   *  write in B-then-A order, and the session's intent queue preserves that
   *  arrival order, so the shell ran the commands backwards. */
  private async _drainDeferredShellSubmissions(bind: BindState): Promise<void> {
    bind.releasing = true
    try {
      while (bind.held.length > 0) {
        // The session this chain belongs to is gone: stop, and touch nothing
        // — not the new bind's queue, not its flag.
        if (this._bind !== bind) break
        if (!this._hasUsableSession) break
        if (!this._startupCanHold(bind)) break
        // Taken before it is submitted: a cancel that lands during the await
        // clears whatever is still queued, and this line's own outcome is the
        // attempt's business (the held window the submit arms).
        const held = bind.held.shift()!
        // A line held for a bind that is gone is dropped, never opened against
        // the one that replaced it (review round 4). The write fences itself
        // too — a loss inside the attempt round trip is the other half — but a
        // stale line should not even open a ledger record or an attempt on a
        // shell nobody typed it for.
        if (!this._bindIsCurrent(held.origin)) {
          log.warn('nocx: a held command was dropped — its session is gone', {
            pane: this.pane.paneId,
            heldGeneration: held.origin.generation,
            generation: this._bindGeneration,
          })
          continue
        }
        let delivered!: () => void
        const settled = new Promise<void>((resolve) => {
          delivered = resolve
        })
        try {
          this.submitFromComposer(
            held.plan.sendLine,
            held.plan,
            held.target,
            delivered,
            held.origin,
          )
        } catch {
          // A submit that cannot start is not a delivery, and the session it
          // would have gone to is gone: stop, do not spin.
          break
        }
        await settled
      }
    } finally {
      // THE FLAG BELONGS TO THIS OBJECT, and only this object is cleared: a
      // chain that outlived its bind must not open the replacement's gate.
      bind.releasing = false
    }
  }

  /** The bind as it is right now: the generation `_bindSession` bumps and the
   *  session id it bound. Taken at the Enter, to judge every later step of that
   *  command against the session it was typed for (review round 6). */
  private _currentBind(): BindIdentity {
    return { generation: this._bindGeneration, sessionId: this.session?.sessionId ?? '' }
  }

  /** Whether this is still the session that bind names.
   *
   *  THE GENERATION ALONE, and that is a correction CI bought (run 42658168728,
   *  e2e/ssh-reconnect.spec.ts). `_bindSession` bumps the generation at its
   *  START and assigns `this.session` much later, after the open answers — and
   *  the composer stays on screen through the whole rebind, so a person's
   *  Enter lands in that window and `_currentBind()` read a NEW generation with
   *  the OLD id. Every later check called that pair stale and dropped a
   *  command typed after the reconnect: a person who reconnects cannot run
   *  anything. The id in the struct is the session the bind was for, worth
   *  naming in a log line, never a comparison key; the generation is the
   *  bind's identity and it moves on every `_bindSession`, including the
   *  reattach of the same id under a new incarnation. */
  private _bindIsCurrent(origin: BindIdentity): boolean {
    return this._bindGeneration === origin.generation
  }

  /** End a bind: the composer's submits stop being held for a session that
   *  is now here, and the ones this bind accepted are offered to it (they go
   *  out only if it is already at a prompt; otherwise its own settle does).
   *
   *  A bind's phase is settled here, so submissions no longer wait for an
   *  opening that already finished. */
  private _finishBind<T extends 'bound' | 'uncertain' | 'no-channel' | 'aborted'>(outcome: T): T {
    if (this._bind.phase === 'opening') {
      this._bind.phase = 'live'
      if (this._startupCanHold()) this._releaseDeferredShellSubmissions()
      else if (this._plainCandidateFailed()) this._settleDeferredShellSubmissions()
      else if (this._bind.integration === null && !this._bind.awaitsIntegration) {
        // THIS SESSION NEVER ASKED FOR A PROMPT MARK, so none is coming and
        // the queue's promise cannot be kept.
        this._settleDeferredShellSubmissions()
      }
    }
    return outcome
  }

  /** A closed or replaced session cannot authorize a delayed command. The
   *  lines go with it: there is no shell left to run them, and the pane they
   *  were typed into is gone. */
  private _cancelDeferredShellSubmissions(): void {
    this._bind.held.length = 0
  }

  /** THE STARTUP ENDED WITHOUT A PROMPT (owner, 2026-11-10; nocx-evj4b.1.8).
   *
   *  A line the -775 queue held was held against a promise: the prompt a live
   *  domain will announce. When the startup settles some other way —
   *  `conventional`/`lost`, or a bind that never asked for integration — that
   *  prompt is not coming, and delivering the line would write into a pty
   *  nobody has proved ready (the far side is still cooked and its startup
   *  chain can read stdin). The line goes back to the person instead: the
   *  editor's draft, where they left it. The composer is not forced on screen
   *  — a conventional pane's input surface is the grid, and the person
   *  submits there once they see the prompt. */
  private _settleDeferredShellSubmissions(): void {
    const held = this._bind.held
    if (held.length === 0) return
    // THE PERSON'S OWN TEXT, NEVER THE RESOLVED ONE (nocx-evj4b.1.8, P1). A
    // place's `sendLine` carries the vault's resolved secret — that is the
    // line the pty is owed, and the whole reason the plan keeps two. A draft
    // restored from it put `curl -H "Authorization: Bearer …"` back in front
    // of the person and, on the next Enter, into ledger history: a secret in
    // clear, twice. `recordLine` is the text they typed, references intact.
    const lines = held.map((entry) => entry.plan.recordLine)
    held.length = 0
    // AND INTO THE TARGET THAT HELD THEM, through the one restore rule
    // (P2): the person may have switched to Ask while the shell was starting,
    // and the line belongs to the shell's draft, never to the question's.
    this._restoreShellDraft(lines)
  }

  /** Show the waiting card and hide the terminal grid for exactly as long as
   *  the axis reads `starting` (nocx-ui8q6.1) — ADR-0024 decision 8's "worst
   *  of both": a raw, half-bootstrapped prompt a keystroke could land on
   *  before the shell has proved itself either way. `isAwaitingIntegration`
   *  is the ONE read of the fact (AD-8); the keystroke drop at the renderer's
   *  onData reads the same two inputs rather than a flag mirrored from here.
   *
   *  Called from two moments (nocx-ui8q6.6, and nocx-ty0hc for the
   *  reclaim/attach half): once synchronously in `_bindSession`, right after
   *  the session handle's ack sets `_awaitsIntegration` and before this pane
   *  can paint a frame, and again from `_applyIntegration`
   *  whenever a fact arrives. The first call is what closes the gap between
   *  the ack and the first session.integrationChanged — before it, this
   *  method only ever ran on a fact, so a session the ack already knew would
   *  start `starting` still had one live frame with nothing hiding it.
   *
   *  A session the ack said never entered the axis keeps `_integration` null
   *  and `_awaitsIntegration` false, `isAwaitingIntegration` is false for it
   *  on both calls, and this method is never asked to hide anything — the
   *  terminal is live from its first frame, which is what "absence is
   *  conventional by design" requires. */
  /** The shell target's id — the target whose drafts this pane restores. */
  private _shellTargetId(): string {
    return this.shellTarget?.id ?? 'shell'
  }

  /** WHETHER A RESTORED SHELL DRAFT IS THE TEXT ON SCREEN (nocx-evj4b.1.8,
   *  P2). One rule, read by the ownership projection: the draft exists (the
   *  editor's, when the shell is the target shown; the stored draft, when it
   *  is not), it is not empty, and the shell is the target being shown. Cleared
   *  by the same read that answers it — a submit or a clear empties the
   *  editor, and with it the keep. */
  private _restoredShellDraft(): boolean {
    const editor = this.editor
    if (editor === null) return false
    const id = this._shellTargetId()
    if (!this._restoredDrafts.has(id)) return false
    if (this.activeTargetId !== id) return false
    if (editor.getDoc().trim() === '') {
      this._restoredDrafts.delete(id)
      return false
    }
    return true
  }

  /** THE ONE PLACE A HANDED-BACK DRAFT IS RECORDED (nocx-evj4b.1.8, P2).
   *  Every path that returns a line to the person passes through here, so the
   *  visibility rule is one rule rather than a fix per path, and the composer
   *  of the target that owns the draft is shown with it when that target is
   *  the one on screen. */
  private _keepRestoredShellDraft(): void {
    const id = this._shellTargetId()
    this._restoredDrafts.add(id)
    if (this.activeTargetId !== id) return
    const editor = this.editor
    // A DRAFT THE PERSON CANNOT SEE IS NOT THEIRS. The startup composer hid
    // when the session settled; the line it now holds is the person's, so the
    // composer comes back with it — and the projection above keeps it there.
    if (editor !== null && !editor.isVisible) editor.show({ focus: false })
  }

  /** HAND A LINE BACK TO THE SHELL DRAFT (nocx-evj4b.1.8). The held lines come
   *  first, then the draft that is there now — the person may have typed a
   *  newer line while the startup was settling, and `insertText` at the caret
   *  put the earlier line into the middle of it ("echo Becho A") or over a
   *  selection. The document is replaced whole. */
  private _restoreShellDraft(lines: string[]): void {
    const id = this._shellTargetId()
    const editor = this.editor
    const active = this.activeTargetId === id
    const current = active ? (editor?.getDoc() ?? '') : (this.targetState.draft(id)?.text ?? '')
    const next = [...lines, ...(current.trim() === '' ? [] : [current])].join('\n')
    const stored = this.targetState.draft(id)
    this.targetState.saveDraft(id, {
      text: next,
      from: next.length,
      to: next.length,
      scrollTop: stored?.scrollTop ?? 0,
    })
    this._keepRestoredShellDraft()
    if (!active || editor === null) return
    editor.replaceDoc(next)
  }

  private _showInitialRemoteGrid(): void {
    const scrollback = this.scrollback
    // Open and attach replay the session's lifecycle and integration before
    // its first screen. A conventional session can then show its actual
    // output, or reveal a frame it received while the startup card was up.
    if (
      this.sshOpts !== undefined &&
      scrollback?.mode === 'idle' &&
      this.lifecycle.state.kind === 'native' &&
      this.lifecycle.domainStack.length === 0 &&
      this._integration?.status !== 'integrated' &&
      !this._awaitsFirstPrompt()
    ) {
      scrollback.setUnstructured()
    }
  }

  /**
   * The pane's one waiting statement, and the ONLY writer of both the card
   * and the scrollback's display while it stands.
   *
   * TWO FACTS ASK FOR IT. The first is the `starting` interval of shell
   * integration (nocx-ui8q6.1): ADR-0024 decision 8's "suppressed prompt with
   * raw input, the worst of both". The second is ALX-3211 — the owner's
   * morning-after report, a fully black pane under a head that said
   * `Waiting for the server · attempt 4`: the transport is being
   * re-established and this pane holds no frame for its binding, so there is
   * nothing to paint and the pane used to say nothing at all.
   *
   * They are one state from where a person sits — nothing to show, and here is
   * why — so they are one surface with two sentences. The scrollback's display
   * is written here and nowhere else for that reason: a second writer is how
   * the grid comes back under a card, or stays hidden after it.
   *
   * A FRAME ENDS IT. The waiting card stands only while the pane has no screen
   * of this binding to draw; the first accepted frame retires it, which is
   * what `_paintFrame` asks for.
   */
  private _syncPaneWaiting(): void {
    if (this._disposed) return
    const message = this._paneWaitingSentence()
    if (message === null || this._paneTarget === null) {
      this._dropPaneWaiting()
      return
    }
    // A CHANGED SENTENCE IS A NEW STATEMENT: the fact behind the card moved,
    // and a card still saying the old one would describe the state it came
    // from. Remount rather than mutate, so the one surface has one message.
    if (this._paneWaitingDispose !== null && this._paneWaitingMessage !== message) {
      this._paneWaitingDispose()
      this._paneWaitingDispose = null
    }
    if (this._paneWaitingDispose === null) {
      this._paneWaitingDispose = mountPaneWaiting(this._paneTarget, message)
      this._paneWaitingMessage = message
      this.scheduleLiveResize()
    }
    if (this.scrollback) {
      // A RUNNING LIFECYCLE FACT IS AUTHENTICATED EVIDENCE THE SHELL STARTED A
      // COMMAND, even while the integration notification still says
      // `starting`: keep the card, but show the scrollback so the running
      // block is not hidden behind it (nocx-ui8q6.1).
      this.scrollback.scrollbackLayout.style.display =
        this.lifecycle.state.kind === 'running' ? '' : 'none'
    }
  }

  /** Drop the waiting statement, if one stands. */
  private _dropPaneWaiting(): void {
    if (this._paneWaitingDispose === null) return
    this._paneWaitingDispose()
    this._paneWaitingDispose = null
    this._paneWaitingMessage = null
    if (this.scrollback) this.scrollback.scrollbackLayout.style.display = ''
    this.scheduleLiveResize()
  }

  /** What the pane is waiting for, in the words of the fact that produced it,
   *  or null when it has something to draw. */
  private _paneWaitingSentence(): string | null {
    // AN OPEN WITH SOMETHING TO SAY OUTRANKS THE PANE'S OWN WAIT (nocx-q9od5):
    // its card names the work inside the call — the helper being copied, a
    // destination being reached — which is more than "reconnecting" can say,
    // and two cards over one pane is two vocabularies for one wait.
    if (this._openingCard !== null) return null
    if (isAwaitingIntegration(this._integration, this._awaitsIntegration)) {
      return INTEGRATION_STARTING_MESSAGE
    }
    return this._awaitsAFirstFrame() ? this._reconnectionSentence() : null
  }

  /**
   * Whether this pane has a connection being re-established and no screen of
   * its own to draw for it (ALX-3211).
   *
   * NO FRAME IS TWO SHAPES, and both are the owner's screenshot. A pane
   * restored in the morning binds nothing — `_cellModel` is null — and a pane
   * that bound a replacement starts from an empty model; either way the live
   * grid is an empty black rectangle until the first frame of this binding
   * lands. The transport's own observation is the second half: only
   * `reconnecting` means the product is working on coming back, which is the
   * one state where a waiting statement is true. `failed` offers its own card
   * and the head's Reconnect, and a healthy transport with no frame has a
   * first open's own card (nocx-q9od5) rather than this one.
   */
  private _awaitsAFirstFrame(): boolean {
    if (this._disposed) return false
    if (this._cellModel?.current() !== undefined && this._cellModel?.current() !== null) {
      return false
    }
    const state = this._connectionStore.current()?.observation.transport.state
    return state === 'reconnecting'
  }

  /** The reconnection's own sentence, naming the machine it is re-establishing
   *  to when this pane knows it — the same destination its opening card would
   *  name, so one wait is not described two ways. */
  private _reconnectionSentence(): string {
    const destination = this._openingDestination()
    return destination === ''
      ? t('connection.reconnecting', 'Reconnecting…')
      : t('connection.reconnectingTo', 'Reconnecting to {host}…', { host: destination })
  }

  /** The session id this content's terminal belongs to — the readScreen
   *  pull's lookup key (nocx-ljfwz). The renderer answers only requests
   *  naming ITS session; a request for any other session is answered
   *  failed by the app-level handler. */
  sessionId(): string {
    return this.session?.sessionId ?? ''
  }

  /** The accepted backend cursor row is the block-coordinate source. The
   *  active-buffer base and viewport-local cursor are combined only here. */
  private currentScreenAnchor(): BlockScreenAnchor | null {
    const snapshot = this._cellModel?.current()
    return snapshot ? blockScreenAnchor(snapshot) : null
  }

  private currentScreenCursorRow(): number {
    return this.currentScreenAnchor()?.row ?? 0
  }

  /** Capture the accepted backend frame for the local frozen Ask view. Screen
   *  rows use the same absolute active-buffer coordinates as session.read. */
  captureLiveFrame(): Promise<CapturedFrame> {
    const snapshot = this._cellModel?.current()
    if (!snapshot) return Promise.reject(new CaptureAbortedError())
    try {
      return Promise.resolve(captureAcceptedScreen(snapshot, fromITheme(getCurrentTheme())))
    } catch (error) {
      return Promise.reject(error instanceof Error ? error : new Error(String(error)))
    }
  }

  /** The frame displayed by the active summoned editor, or null otherwise. */
  pinnedFrame(): CapturedFrame | null {
    return this._pinnedFrame
  }
  /** Runtime effects are already authenticated and identity-bearing. Keep
   * their policy here, at the session boundary, rather than routing them
   * through the renderer or reparsing the byte mirror. */
  private _handleRuntimeEffect(effect: SessionEffect): void {
    if (effect.kind === 'bell') {
      this.host?.requestAttention()
      const sid = this.session?.sessionId
      if (!sid) return
      void new NotifyClient(this.client.dispatcher)
        .bell({ sessionId: sid })
        .catch((err: unknown) => {
          log.warn('nocx: bell not reported', {
            sid,
            error: err instanceof Error ? err.message : String(err),
          })
        })
      return
    }
    if (effect.kind === 'notification') {
      const sid = this.session?.sessionId
      if (!sid) return
      void new NotifyClient(this.client.dispatcher)
        .raise({ sessionId: sid, title: effect.title, body: effect.body })
        .catch((err: unknown) => {
          log.warn('nocx: notification not raised', {
            sid,
            error: err instanceof Error ? err.message : String(err),
          })
        })
      return
    }
    if (effect.kind === 'clipboard' && effect.body !== '') {
      this._handleClipboardWrite(effect.body)
    }
  }

  private _handleClipboardWrite(text: string): void {
    if (this.gate.granted) {
      this.clipboard.writeText(text).catch((err) => {
        console.warn('nocx: clipboard write failed (session effect)', err)
      })
      return
    }
    if (this.gate.suppressed || this.banner.shown) return
    void this.banner.show().then((choice) => {
      if (choice === 'allow') {
        this.gate.allow()
        this.clipboard.writeText(text).catch((err) => {
          console.warn('nocx: clipboard write failed (session effect)', err)
        })
      } else if (choice === 'suppress') {
        this.gate.suppress()
      }
    })
  }

  private _resetFrameMetadataSession(sessionId: string, force = false): void {
    if (!force && this._metadataSessionId === sessionId) return
    this._metadataSessionId = sessionId
    this._frameTitle = undefined
    this._frameCwdPath = undefined
  }

  private _applyTerminalTitle(title: string): void {
    const trimmed = title.trim()
    if (trimmed === this._frameTitle) return
    this._frameTitle = trimmed
    if (trimmed === '') {
      this._clearedCommandId = this.latestRunningRecord()?.id ?? null
    }
    this.env?.recordTitle(trimmed)
  }

  private _applyTerminalCwd(path: string): void {
    if (path === this._frameCwdPath) return
    this._frameCwdPath = path
    this.env?.recordCwd(path)
  }

  /** Apply alternate-screen presentation only from a locally accepted backend
   *  frame. The frame is the same revision the painter shows; no second
   *  authority decides buffer identity. */
  private _applyBufferKind(type: 'normal' | 'alternate'): void {
    if (this._bufferType === type) return
    const thawing = this._bufferType === 'alternate' && type === 'normal'
    this._bufferType = type
    // The ask interval ends at the program's thaw: the frozen presentation
    // goes, and the ONE owner of closing decides what happens to the turns
    // with it. A command still running keeps them behind the chip; a
    // finished one seats them before normal-buffer ownership resumes.
    if (thawing && this._summoned) this._putSummonAway()
    // Buffer is an axis of its own (ADR-0024 §6); it never restores lifecycle
    // ownership. The runtime's frame supplies this state independently.
    this.lifecycle.setBuffer(type)
    if (type === 'alternate') {
      // THE SWITCH IS PRESENTATION, NOT GEOMETRY (ADR-92zzg2y2). The fit is the
      // same box in both modes, so there is no resize to request, nothing to
      // present on a borrowed grid and nothing to hold the person's input for.
      this.scrollback?.enterFullscreen()
      this.refitIfResized()
    } else {
      // A conventional terminal stays unstructured: the scrollback-block
      // model never takes over (ADR-0024 §4). Exit fullscreen before deciding
      // which layout the lifecycle currently owns.
      this.scrollback?.exitFullscreen()
      if (
        fallsToConventionalGrid(
          shellStateFromLifecycle(this.lifecycle.state, this.lifecycle.domainStack),
        )
      ) {
        this.scrollback?.setUnstructured()
      } else if (this.lifecycle.state.kind === 'running') {
        // A command still in flight owns the live region until its completion
        // freezes the block. A ready prompt returns to the structured idle
        // layout (nocx-u7uh.26).
        this.scrollback?.setRunning()
      }
    }
    // Read pane context after the transition because it reads scrollback.mode.
    this._syncPaneContext()
  }

  /** Report the lane's buffer kind to the backend (agent.laneInteractivity,
   *  ADR-0020 decision 3): an accepted frame reports the buffer change, and the
   *  backend decides the awaiting-takeover transition from it. Fire-and-
   *  forget — the backend treats a refused report (a stale session, a
   *  closed lane) as nothing to transition; a lost report costs only a
   *  delayed transition, and the next change re-reports. */
  private reportLaneBufferKind(bufferKind: 'normal' | 'alternate'): void {
    const sid = this.session?.sessionId
    if (!sid) return
    void this.client.call('agent.laneInteractivity', { sessionId: sid, bufferKind }).catch(() => {})
  }

  /** Raise the degraded-session card, unless the user has already answered
   *  for this shell — or closed this very card in this tab.
   *
   *  Nothing is written here. The card being drawn used to record the (shell,
   *  reason) pair on this machine, which meant a glance spent it and the next
   *  session with the same shell and the same reason said nothing at all
   *  (nocx-wfxz). The only persistent record is the one the user asks for. */
  private _maybeShowIntegrationNotice(fact: SessionIntegrationChanged): void {
    const target = this._paneTarget
    const reason = fact.reason ?? 'unknown'
    if (!target || this._noticeDispose) return
    // A PLAIN SSH SHELL ALREADY CARRIES THIS SENTENCE (nocx-ygfkq). The head
    // states `Plain SSH · <why> · Blocks unavailable` for the whole life of
    // the shell, and this card repeated the integration half of it in a second
    // banner — two surfaces for one condition is how a person learns to skip
    // both. The card is for a shell that SHOULD have integrated and did not;
    // a plain shell never claimed it would.
    if (this._connectionStore.current()?.observation?.transport.state === 'plain') return
    if (this._closedReasons.has(reason)) return
    if (this._silencedShells.isSilenced(fact.shell)) return
    this._noticeDispose = mountIntegrationNotice(target, {
      fact,
      recording: this._recording(),
      copy: (text) => this.clipboard.writeText(text),
      onSuppressShell: () => {
        this._silencedShells.silenceShell(fact.shell)
        this._closedReasons.add(reason)
        this._dropIntegrationNotice()
      },
      onDismiss: () => {
        this._closedReasons.add(reason)
        this._dropIntegrationNotice()
      },
    })
    // The card takes its height off the top of the pane (nocx-rzvq), so the
    // scroller is smaller than the grid fitted to it. Same re-measure the
    // editor appearing and disappearing already goes through — the pane's
    // own box is unchanged, so the viewport observer never fires for this.
    this.scheduleLiveResize()
  }

  /** Acknowledge the restoration (ADR-0024 decision 8) once the shell's
   *  one-shot recovery fence matched and the conventional presentation is
   *  applied. The acknowledgement is deliberately narrow — session identity
   *  and the generation; the backend validates it against the episode it
   *  opened, and the transition permits only Lost → Native. Cleared on
   *  success; a refusal keeps the episode pending but releases this
   *  acknowledgement claim so a later fence replay may retry. */
  private async _ackRecovery(): Promise<void> {
    if (
      !this._recovery ||
      !this._recovery.sighted ||
      this._recoveryAcking ||
      !this.session ||
      this._sessionExited
    )
      return
    const rec = this._recovery
    const bindGeneration = this._bindGeneration
    const sessionId = this.session.sessionId
    this._recoveryAcking = true // claim the episode: exactly one ack per fence
    this._recoveryAckClaim = {
      bindGeneration,
      sessionId,
      episodeId: rec.episodeId,
    }
    try {
      await new LifecycleClient(this.client.dispatcher).recoverAck(sessionId, rec.episodeId)
      const claim = this._recoveryAckClaim
      if (
        claim === null ||
        claim.bindGeneration !== bindGeneration ||
        claim.sessionId !== sessionId ||
        claim.episodeId !== rec.episodeId ||
        this._bindGeneration !== bindGeneration ||
        this.session?.sessionId !== sessionId ||
        this._recovery?.episodeId !== rec.episodeId
      ) {
        return
      }
      this._recovery = null
      this._recoveryAckClaim = null
      this._recoveryAcking = false
    } catch (e) {
      const claim = this._recoveryAckClaim
      if (
        claim === null ||
        claim.bindGeneration !== bindGeneration ||
        claim.sessionId !== sessionId ||
        claim.episodeId !== rec.episodeId ||
        this._bindGeneration !== bindGeneration ||
        this.session?.sessionId !== sessionId ||
        this._recovery?.episodeId !== rec.episodeId
      ) {
        return
      }
      // A refusal is usually the backend's own bookkeeping (stale
      // generation, superseded establishment, replaced subscriber),
      // and then the replay simply does not come. Retrying costs one
      // refused call in that case and recovers the session in the
      // case that matters, so releasing is the safe direction.
      log.warn('nocx: recovery acknowledgement refused', {
        reason: e instanceof Error ? e.message : String(e),
        episodeId: rec.episodeId,
      })
      this._recoveryAckClaim = null
      this._recoveryAcking = false
    }
  }

  /** Update the editor's recovery chip: the single action when one exists,
   *  hidden when none apply. The chip IS the action — one click, no
   *  popover (nocx-atyf.2). */
  private _renderRecovery(): void {
    if (!this.editor) return
    // ADR-0024 decision 8, the interval: while a restoration episode is
    // pending — the channel died and nocx has not yet matched the shell's
    // recovery fence — the session is neither an authenticated terminal nor
    // advertised as a usable conventional one, and no editor is offered at
    // any point inside the span.
    if (this._recovery) {
      this.editor.setRecoveryAction(null, () => {})
      return
    }
    const eligible = this.lifecycle.buffer === 'normal'
    const authorized = this._policy !== 'raw'
    const actions = deriveActions({
      shellState: this._shellState,
      presentation: this._presentation,
      // The renderer cannot tell bootstrap from installed delivery without
      // an accepted observation (the passport that used to carry it is
      // deleted); markers present means the launcher delivered by one of
      // the script carriers.
      observedDelivery: 'none',
      authorized,
      eligible,
    })
    if (actions.length === 0) {
      this.editor.setRecoveryAction(null, () => {})
      return
    }
    const action = actions[0]
    // SEVERED (ADR-0024 §4): the integrate/retry actions are deleted with
    // the in-band tier; the surviving editor-presentation actions both
    // restore the editor presentation.
    this.editor.setRecoveryAction(t(action.labelKey), () => this._restoreEditor())
  }
  private _restoreEditor(): void {
    this.nativeMode = false
    // The kernel is the authority; the sync shows the editor because the
    // axis says PromptReady — and the user's own escape latch is now off.
    this._syncLifecycleOwnership()
  }

  /** The current input presentation, exposed for context menu and palette
   *  (nocx-atyf.5). 'editor' means the nocx command editor is active;
   *  'terminal' means conventional terminal input is in use. */
  get presentation(): InputPresentation {
    return this._presentation
  }

  /** The observed shell state, exposed for the e2e and unit seams. */
  get shellState(): ShellState {
    return this._shellState
  }

  /** Switch to terminal input for this session (nocx-atyf.5). The escape
   *  hatch — the editor hides, keys route as structured intents, and the prompt
   *  is restored. Session-scoped; a new session starts with the default. */
  switchToTerminalInput(): void {
    if (this.nativeMode) return
    this.enterNativeMode()
  }

  /** The snippet palette chord fired in this pane — from terminal input
   *  or the editor's arbiter. Both paths close the pane's own
   *  floating surfaces first (the palette owns the keys once it opens;
   *  the surfaces never stack), then delegate to the composition root's
   *  ONE opener (AD-8 — a second opener would be a second owner of the
   *  chord). */
  private handleSnippetChord(): void {
    this.completion?.dismiss()
    this.promptVault?.closePicker()
    this.recall?.dismiss()
    this.hooks.onSnippetChord?.()
  }

  /** Switch back to the nocx command editor (nocx-atyf.5). Only works when
   *  the shell is integrated and the prompt is trusted. */
  switchToEditorInput(): void {
    if (!this.nativeMode) return
    this._restoreEditor()
  }

  get policy(): HostMode {
    return this._policy
  }

  /** Ask the user once whether to enable the command editor for this
   *  destination (nocx-atyf.3). The answer is remembered per destination
   *  so later transitions are silent. */

  /** The native-mode escape (ADR-0004 §1, nocx-4ff.9): latch native input —
   *  the editor never shows again this session, keys route raw, and the
   *  remote prompt is restored to visible (the one-way guarantee that the
   *  user is never trapped). This is the capability popover's "Use native
   *  input" action AND the Ctrl/Cmd+Shift+. chord — one path, not two.
   *
   *  One-way on purpose: the remote marker-only prompt contract stops
   *  emitting markers when it is unset (zsh removes its precmd hook; bash
   *  stops the A marker), so a fresh integration — not a presentation
   *  toggle — is what returns to command blocks. The capability chip still
   *  states "Native input" and the popover offers nothing while latched. */
  /** Who owns input in this pane right now — the ONE derivation behind
   *  every fire policy. The contract lives on the InputOwner type; a
   *  caller reads this once and never re-derives the answer (AD-8). */
  private inputOwner(): InputOwner {
    if (this.editor?.isVisible === true) return 'editor'
    if (this.session !== null) return 'pty'
    return 'none'
  }

  /** Whether ONE command is running in this pane right now — "the active
   *  block", in the owner's words.
   *
   *  The lifecycle kernel already answers this (ADR-0024 §5: an attempt is
   *  open from submit or authenticated start until an authenticated
   *  same-domain completion), so nothing here re-derives it from a block's
   *  CSS class or from the byte stream. One PTY has one foreground process
   *  group, so "the active block" is unambiguous: this is the pane's one
   *  execution, and it is what both the summon and the interrupt address.
   *
   *  An assistant run has one additional authoritative local fact while its
   *  lifecycle submit is in flight: the agent-run waiter is armed only after
   *  the ordinary command path has opened its block. Include that interval so
   *  Stop cannot lose the command between block creation and the lifecycle
   *  acknowledgement. */
  private hasRunningCommand(): boolean {
    const st = this.lifecycle.state
    if (st.kind === 'running' && st.attempt.state === 'open') return true
    const running = this.scrollback?.blockManager.runningBlock
    return running !== null && running !== undefined && this.agentRuns.has(running)
  }

  /** Whether the editor can begin a capture transaction. No presentation
   *  state changes here: the frame and marker are installed only after the
   *  renderer has produced a settled snapshot. */
  /**
   * ONE arbiter chain (design §8.9.4 — three surfaces, one keyboard).
   *
   * A METHOD RATHER THAN A CLOSURE because it now has two callers, and
   * that is the whole point: the editor asks it for a key typed into the
   * prompt, and the target chord's one owner asks it before acting on a
   * chord pressed from anywhere else in the pane. Two callers, one
   * decision — the alternative is the chord re-deriving "is a surface
   * open" from the DOM, which is the second answer AD-8 forbids.
   */
  private arbitrateEditorKey(e: KeyboardEvent): boolean {
    // Every decision here is traced (off by default — `window.nocxDebug
    // = true` in devtools): which surface got the key and why is the
    // diagnosis for "my key did the wrong thing", and the chain's
    // evaluation order is the accident that reads as ownership unless
    // the decision is stated. The gate is checked BEFORE any field is
    // built: with tracing off, a keystroke costs nothing but the check.
    // The snippet palette chord (⌥⌘P, snippets/chord.ts) opens the
    // palette from anywhere in the editor, exactly like recall's
    // shortcut: checked BEFORE the surfaces so it cannot be swallowed
    // by one of them, and opening it closes them — the palette owns
    // the keys now (the surfaces never stack). Both keyboard paths
    // (this arbiter and terminal input) land in handleSnippetChord,
    // which delegates to the composition root's ONE opener.
    if (isSnippetChord(e)) {
      if (isDecisionTracing()) {
        logDecision('arbiter', {
          surface: 'snippet-palette',
          key: keyLabel(e),
          why: 'the snippet chord opens the palette',
        })
      }
      this.handleSnippetChord()
      return true
    }
    // Recall first: the shortcut opens it from anywhere, and an open
    // recall owns its keys. Opening it closes the other surfaces.
    const recallWasOpen = this.recall!.isOpen
    const consumed = this.recall!.handleKey(e)
    if (this.recall!.isOpen) {
      this.completion?.dismiss()
      this.promptVault?.closePicker()
    }
    if (consumed) {
      if (isDecisionTracing()) {
        logDecision('arbiter', {
          surface: 'recall',
          key: keyLabel(e),
          why: recallWasOpen ? 'recall is open; it owns its keys' : 'recall shortcut',
        })
      }
      return true
    }
    // The picker outranks completion: while it is open its keys
    // (arrows, Enter, Tab, Esc) belong to it, and a Right/End ghost
    // accept must never insert completion text into the line under the
    // picker.
    if (this.promptVault!.isPickerOpen) this.completion?.dismiss()
    if (this.promptVault!.handleKey(e)) {
      if (isDecisionTracing()) {
        logDecision('arbiter', {
          surface: 'picker',
          key: keyLabel(e),
          why: 'picker is open; it owns its keys',
        })
      }
      return true
    }
    // The ownership decision above, applied: an open selectable
    // dropdown owns bare ArrowUp/ArrowDown — its footer promises
    // navigation — so they are routed to it explicitly and can never
    // fall through to the editor's recall gesture. Everything else
    // (Enter, Tab, Esc, Right/End, typing) still goes to the
    // completion controller's ordinary handling.
    if (this.completion!.ownsArrows(e)) {
      if (isDecisionTracing()) {
        logDecision('arbiter', {
          surface: 'completion',
          key: keyLabel(e),
          why: 'dropdown is open; bare arrows belong to it',
        })
      }
      return this.completion!.handleKey(e)
    }
    const handled = this.completion?.handleKey(e) ?? false
    if (handled) {
      if (isDecisionTracing()) {
        logDecision('arbiter', {
          surface: 'completion',
          key: keyLabel(e),
          why: 'completion consumed the key',
        })
      }
      return true
    }
    if (isDecisionTracing()) {
      logDecision('arbiter', {
        surface: 'editor',
        key: keyLabel(e),
        why: 'no surface claimed the key',
      })
    }
    return false
  }

  private canSummonEditor(): SummonDecision {
    const editor = this.editor
    if (editor === null) {
      // The gesture listener is installed after the editor, so this is a
      // silent DOM invariant rather than a user-reachable refusal.
      return { kind: 'invariant', reason: 'editor-missing' }
    }
    if (editor.isVisible) return { kind: 'silent', reason: 'editor-visible' }
    if (this._summonPending) return { kind: 'silent', reason: 'summon-pending' }
    // A summon owns its frame and markers until it unwinds.
    if (this._summoned) return { kind: 'silent', reason: 'summon-active' }
    if (!this.hasRunningCommand()) return { kind: 'silent', reason: 'no-running-command' }
    if (this.nativeMode) {
      return {
        kind: 'speak',
        reason: 'native-mode',
        message: t(
          'terminal.assistant.nativeInput',
          'Native input is active — enable command editor to ask the assistant.',
        ),
      }
    }
    const targets = this.inputTargets
    const agentId = this.agentTarget?.id
    if (targets === null || agentId === undefined) {
      return {
        kind: 'speak',
        reason: 'missing-assistant-target',
        message: t('terminal.noAssistant', 'This pane has no assistant.'),
      }
    }
    const frameHost = this.scrollback?.terminalLiveContainer
    if (frameHost === undefined) {
      // The mounted gesture listener always has a live terminal container; this is a
      // silent DOM invariant, not a refusal a person can reach.
      return { kind: 'invariant', reason: 'missing-live-container' }
    }
    const markerHost = editor.root.querySelector<HTMLElement>('.nocx-editor-controls')
    if (markerHost === null) {
      // The mounted editor always has its chrome row; this is a silent DOM
      // invariant, not a refusal a person can reach.
      return { kind: 'invariant', reason: 'missing-marker-host' }
    }
    return { kind: 'ok', editor, targets, agentId }
  }

  /** Find the block that owns the screen this ask will describe. The
   * lifecycle can still be running after the block's visual freeze has
   * released the manager's running slot, so retain that attempt-bound block.
   * A background child has no open attempt; in that case the most recent
   * frozen block is eligible only after a newer accepted backend frame.
   * `frozenOnly` excludes an un-frozen manager slot, which is stale once the
   * lifecycle has returned to the prompt.
   *
   * "Newer frames" is measured from the SCREEN HANDBACK, not from the freeze.
   * The shell's prompt is written after the freeze, so a baseline stamped
   * there is true of every finished command that printed anything — which is
   * how a person who marked block A was handed block B as well, under the
   * sentence calling it the current screen of a full-screen program
   * (nocx-7l4ex.21). The handback closes on the prompt's own last byte, so
   * what survives this test is a screen something is still writing — and a
   * newer revision with the same text is not that (_screenWrittenSinceHandback). */
  private automaticAttachmentOwner(frozenOnly = false): BlockRecord | null {
    const scrollback = this.scrollback
    const manager = scrollback?.blockManager
    if (scrollback === null || manager === undefined) return null
    if (!frozenOnly && manager.runningBlock !== null) return manager.runningBlock
    const state = this.lifecycle.state
    if (!frozenOnly && state.kind === 'running' && state.attempt.state === 'open') {
      return manager.blockForAttempt(state.attempt.id)
    }
    const frozen = this._lastFrozenBlock
    if (
      this._screenHandbackAwaitingBoundary ||
      frozen === null ||
      !this._screenWrittenSinceHandback() ||
      !manager.blocks.includes(frozen) ||
      !scrollback.scrollbackInner.contains(frozen.el)
    )
      return null
    return frozen
  }

  /** Whether the accepted screen changed after the prompt handed it back.
   *  Compared as text against the baseline, so a frame that only re-lays the
   *  same screen (a resize, and the prompt the shell redraws for it) does not
   *  make the finished command the current screen of a full-screen program. */
  private _screenWrittenSinceHandback(): boolean {
    const current = this._cellModel?.current() ?? null
    if (current === null || current.revision <= this._screenHandbackRevision) return false
    const baseline = this._screenHandbackSnapshot
    return baseline === null || screenText(current) !== screenText(baseline)
  }

  /** Capture the current screen for a visible-editor Ask transition. Unlike
   *  summonEditor this changes no layout: the frame is pinned for session.read
   *  and its owner is shown in the grant chip. */
  private async captureAutomaticFrozenFrame(owner: BlockRecord): Promise<void> {
    if (this._automaticCapturePending || this._summoned || this.editor === null) return
    const editor = this.editor
    const targets = this.inputTargets
    const agentId = this.agentTarget?.id
    if (targets === null || agentId === undefined) return
    this._automaticCapturePending = true
    try {
      const frame = await this.captureLiveFrame()
      if (
        this._disposed ||
        this.editor !== editor ||
        !editor.isVisible ||
        targets.active().id !== agentId ||
        !this.scrollback?.blockManager.blocks.includes(owner) ||
        // The boundary can arrive while capture yields to commit. Re-evaluate the
        // shared owner predicate so the finished command's prompt cannot win.
        this.automaticAttachmentOwner(true) !== owner
      )
        return
      this._automaticFrameOwner = owner
      this._pinnedFrame = frame
      this._summonedCommand = owner
      if (this._pendingAutomaticAttachment === owner) this._pendingAutomaticAttachment = null
      this.grantController?.setAutomaticBlock(this.automaticFrozenGrant())
    } catch {
      // If the pane closes during the transition, leave the ordinary Ask
      // surface unchanged rather than pinning an incomplete capture.
    } finally {
      this._automaticCapturePending = false
    }
  }

  /** End the frozen screen's hold at the boundary that names it. */
  private _applyPromptBoundary(requiredScreenRevision: number): void {
    if (!this._awaitsIntegration) this._settle()
    this._screenHandbackRevision = requiredScreenRevision
    const handback = this._cellModel?.current() ?? null
    // The screen AT handback, never a later one: if the named revision is no
    // longer the accepted one, there is no baseline to compare against and
    // every later screen counts as written (which can only attach more, and
    // never hides the screen the person asked about).
    this._screenHandbackSnapshot = handback?.revision === requiredScreenRevision ? handback : null
    this._screenHandbackAwaitingBoundary = false
    // A repaint may have been accepted while this boundary was still in
    // flight. It is the screen the person asked about, so offer it now
    // rather than requiring another frame to arrive.
    this._offerPendingAutomaticAttachment()
  }

  /** Take one frame for a hidden pane: the first of a burst now, the rest at
   *  the display's own cadence (nocx-07ymy). */
  private _holdHiddenFrame(frame: SessionFrame): void {
    const current = this._cellModel?.current()
    if (
      (this._deferredPromptBoundary !== null && frame.revision >= this._deferredPromptBoundary) ||
      (current &&
        (frame.state.title !== current.state.title ||
          frame.state.cwd?.path !== current.state.cwd?.path ||
          frame.state.cwd?.host !== current.state.cwd?.host))
    ) {
      this._heldHiddenFrame = frame
      this._applyHeldHiddenFrame()
      return
    }
    if (this._hiddenGateOpen) {
      this._hiddenGateOpen = false
      this._acceptFrame?.(frame)
      this._closeHiddenGateAfterAFrame()
      return
    }
    this._heldHiddenFrame = frame
  }

  /** Apply what the hidden pane holds, then keep the gate shut for one more
   *  animation frame or open it again when nothing is waiting. */
  private _closeHiddenGateAfterAFrame(): void {
    if (this._heldHiddenHandle !== 0) return
    this._heldHiddenHandle = requestAnimationFrame(() => {
      this._heldHiddenHandle = 0
      // Becoming visible flushes the held frame from setVisible, before the
      // pane paints.
      if (this._active) return
      if (this._heldHiddenFrame === null) {
        this._hiddenGateOpen = true
        return
      }
      this._applyHeldHiddenFrame()
      this._closeHiddenGateAfterAFrame()
    })
  }

  /** Apply the frame a hidden pane was holding, or nothing if it holds none. */
  private _applyHeldHiddenFrame(): void {
    const frame = this._heldHiddenFrame
    this._heldHiddenFrame = null
    if (frame === null || this._disposed) return
    this._acceptFrame?.(frame)
  }

  /** Drop whatever a hidden pane was holding, and let the next frame in. */
  private _releaseHiddenFrames(): void {
    if (this._heldHiddenHandle !== 0) {
      cancelAnimationFrame(this._heldHiddenHandle)
      this._heldHiddenHandle = 0
    }
    this._heldHiddenFrame = null
    this._hiddenGateOpen = true
  }

  /** Apply a boundary that arrived before its screen (nocx-atpw5.1.28). */
  private _applyDeferredPromptBoundary(): void {
    const required = this._deferredPromptBoundary
    if (required === null) return
    const accepted = this._cellModel?.current() ?? null
    if (accepted === null || accepted.revision < required) return
    this._deferredPromptBoundary = null
    this._applyPromptBoundary(required)
  }

  /** Attach the frozen owner whose requested accepted frame has now arrived.
   *  This is still the one shared owner predicate: the pending block must be
   *  the block that predicate returns, so a later freeze or a prompt redraw
   *  cannot turn a deferred ask into an attachment of some other screen. */
  private _offerPendingAutomaticAttachment(): void {
    const pending = this._pendingAutomaticAttachment
    if (pending === null || this._summoned || this._automaticCapturePending) return
    if (this.automaticAttachmentOwner(true) !== pending) return
    void this.captureAutomaticFrozenFrame(pending)
  }

  private clearAutomaticFrozenFrame(): void {
    if (this._summoned) return
    this._pendingAutomaticAttachment = null
    this._pinnedFrame = null
    this._automaticFrameOwner = null
    this._summonedCommand = null
    this.grantController?.setAutomaticBlock(null)
  }

  /** Build the one automatic grant for the captured frozen screen. The
   * attachment is derived from the same frozen command block that owns the
   * display, and carries no copied rows or frame payload. */
  private automaticFrozenGrant(): GrantBlock | null {
    const owner = this._automaticFrameOwner
    if (this._pinnedFrame === null || owner === null) return null
    const grant = grantBlockFromElement(owner.el)
    // The owner was pinned when the frame passed its async validity checks;
    // it is not recomputed from whichever block is running now.
    return grant === null ? null : { ...grant, state: 'running', automatic: true }
  }

  private async ensureAgentReady(): Promise<boolean> {
    if (!this.readiness) return false
    await this.assistantChatChange?.catch(() => undefined)
    return this.readiness.ensureReady((message) => {
      showToast({ level: 'warning', message })
      this.hooks.onOpenAgentSettings?.()
    })
  }

  /** Summon the editor over a running command, in ask mode (nocx-92gfl).
   *
   *  The accepted backend frame is the one owner of the visible grid. Capture
   *  therefore happens before this transaction changes editor visibility or
   *  target state. New backend frames continue arriving while the captured DOM
   *  view is shown over the live terminal.
   *
   *  Returns whether it summoned, so a caller can consume a successful
   *  gesture without creating a second input path. */
  private async summonEditor(decision: SummonDecision): Promise<boolean> {
    if (decision.kind === 'silent' || decision.kind === 'invariant') return false
    if (decision.kind === 'speak') {
      showToast({ level: 'warning', message: decision.message })
      return false
    }
    const { editor, targets, agentId } = decision
    const owner = this.automaticAttachmentOwner()
    // Alternate-buffer programs are not a refusal: the editor is an overlay,
    // so their grid keeps its size and the program receives no resize.

    this._summonPending = true
    // The accepted frame carries the viewport's absolute base row. Alternate
    // buffers begin at zero; normal-buffer captures keep their shared row anchor.
    try {
      if (!(await this.ensureAgentReady())) return false
      const frame = await this.captureLiveFrame()
      // The command may have finished, the tab may have closed, or another
      // path may have shown the editor while capture was in flight. All are
      // refusals: no stale frame, marker, placement or target mutation.
      if (
        this._disposed ||
        this.editor !== editor ||
        editor.isVisible ||
        !this.hasRunningCommand() ||
        this.nativeMode ||
        this.scrollback?.terminalLiveContainer === undefined
      ) {
        return false
      }

      const frameHost = this.scrollback?.terminalLiveContainer
      if (frameHost === undefined) return false
      // THE SAME CHAT COMES BACK (ALX-3364). A concealed stack already holds
      // this command's turns in ask order; re-summoning must reveal that stack,
      // never start a second conversation beside it.
      if (this._summonHidden && owner !== null && this._summonedCommand?.el === owner.el) {
        if (this._summonStack !== null) delete this._summonStack.dataset.concealed
        this._summonHidden = false
        this._clearSummonChip()
      } else if (this._summonHidden || this._summonedAnswers.length > 0) {
        // A different command's chat was still waiting: seat it before this
        // one takes the stack, so no turn is ever placed under the wrong
        // command.
        this._seatSummonedAnswers()
      }
      if (!this._placeEditorInSummonStack(editor)) return false
      // THE FROZEN PHOTOGRAPH BELONGS TO THE BLOCK THIS SUMMON IS OVER, and
      // that is `owner` — whichever buffer it paints in. Two things were
      // wrong here (nocx-hp8p2.4). automaticAttachmentOwner(true) demanded a
      // block that had already FROZEN, which a program still running never
      // has; and the alternate-buffer gate excluded the commonest case there
      // is, because procps `top` owns the whole viewport WITHOUT taking the
      // alternate screen — the shape ask-about-full-screen-program.spec.ts
      // already names as "a key-owning full-viewport normal-buffer program …
      // mirrors top's screen ownership". Between them, the owner pressed
      // Ctrl+Enter over `top`, watched the screen freeze, and asked a
      // question that carried nothing — a grant chip counting zero, and an
      // assistant answering from no context at all.
      //
      // This is not the over-attachment nocx-7l4ex.21 fixed. That one is the
      // path where NOBODY summoned — toggleInputTarget's automatic capture,
      // which still asks automaticAttachmentOwner(true) and still refuses
      // anything but a validated frozen screen. Here the person made the
      // gesture over this command, and the pinned frame on screen is the
      // product's promise about which screen the question carries.
      const automaticOwner = owner

      const view = createCapturedFrameView(frame)
      this._freezeFrameParentPosition = frameHost.style.position
      frameHost.style.position = 'relative'
      frameHost.appendChild(view)
      this._pinnedFrame = frame
      this._freezeFrameView = view

      // THE DRAWER OWNS ITS OWN HEADER (ALX-3374 / nocx-ti30g). The status
      // and the × used to sit in the composer's 22px chrome row, beside the
      // path and the agent controls; the header built with the stack says the
      // same facts in a 32px band of their own and stays there for the whole
      // dialogue, empty or not.
      // The first paint too, not only later changes: the observer fires on
      // the next frame, and until then the screen would be full height under
      // an assistant that is already on top of it.
      this._syncFrozenScreenBox()
      this._automaticFrameOwner = automaticOwner
      this._summonedCommand = owner
      this.grantController?.setAutomaticBlock(this.automaticFrozenGrant())

      this._summonRestoreTargetId = targets.active().id
      this._summoned = true
      targets.setActive(agentId)
      // Set placement before showing or focusing: the visible editor must
      // never spend a frame in the pane's flex layout.
      this._setEditorPlacement('overlay')
      this._syncLifecycleOwnership()
      editor.focus()
      return true
    } catch {
      // A missing or invalid accepted frame leaves the pane exactly as it
      // was. No display marker claims a screen that was never captured.
      if (!this._summoned) {
        this._restoreEditorHome()
        this._removeSummonStackIfEmpty()
      }
      return false
    } finally {
      this._summonPending = false
    }
  }

  /** Keep the editor's one DOM surface in either the prompt flow or the
   *  overlay layer. The placement is presentation only; target and draft
   *  ownership remain in the registry and editor. */
  private _setEditorPlacement(placement: 'inline' | 'overlay'): void {
    const root = this.editor?.root
    if (!root) return
    root.dataset.placement = placement
    // The card itself names the surface placing it (ALX-3374 / nocx-ti30g):
    // the pane's own composer is an inset card, the drawer's is a docked band
    // with one shared inset. The hints follow the same placement — in the
    // drawer Enter asks and the chord hides, so naming `run` there promised
    // an action the surface cannot perform.
    this.editor?.setComposerSurface(placement === 'overlay' ? 'summon' : 'inline')
  }

  /** Create (once) the presentation-owned absolute stack. The answer list is
   * the scrollable flex child; the existing editor is moved beside it only
   * while the summon is active. */
  private _ensureSummonStack(): { stack: HTMLElement; answers: HTMLElement } | null {
    if (this._summonStack !== null && this._summonAnswerList !== null) {
      return { stack: this._summonStack, answers: this._summonAnswerList }
    }
    const pane = this._paneTarget
    if (pane === null) return null
    const stack = document.createElement('div')
    stack.className = 'nocx-summon-stack'
    const answers = document.createElement('div')
    answers.className = 'nocx-summon-answers'
    stack.appendChild(this._buildSummonSeam(pane, answers))
    stack.appendChild(this._buildSummonHeader())
    stack.appendChild(answers)
    pane.appendChild(stack)
    this._summonStack = stack
    this._summonAnswerList = answers
    this._summonTail = new TailFollow()
    // Every source of a height change reaches the frozen screen through one
    // observer rather than through each caller remembering: the seam's drag,
    // the composer growing with a long question, an answer arriving, a pane
    // resize.
    if (typeof ResizeObserver === 'function') {
      this._summonStackObserver = new ResizeObserver(() => this._syncFrozenScreenBox())
      this._summonStackObserver.observe(stack)
    }
    if (this._summonAnswersHeight !== null) {
      this._applySummonAnswersHeight(answers, this._summonAnswersHeight)
    }
    return { stack, answers }
  }

  /** The edge between the frozen screen and the assistant, as the kit's own
   *  separator (ui/resize-handle) rather than a hand-rolled hit area — a
   *  surface PLACES a kit component and never rebuilds one (ui/README).
   *
   *  Horizontal, measuring the pane AFTER it: the screen is above, the
   *  assistant below, so ArrowUp gives the assistant room and ArrowDown
   *  gives it back to the program.
   *
   *  THE CEILING IS THE FEATURE, not a nicety. This whole surface is "ask
   *  ABOUT a full-screen program WITHOUT leaving it", so a drag may never
   *  push the program off the pane — `summonAnswersCeiling` keeps a band of
   *  screen visible whatever the person does, which is the same promise the
   *  stylesheet's `max-height` made before the edge became draggable. */
  private _buildSummonSeam(pane: HTMLElement, answers: HTMLElement): HTMLElement {
    const seam = document.createElement('div')
    seam.className = 'nocx-summon-seam'
    const [height, setHeight] = createSignal(this._summonAnswersHeight ?? this.summonAnswersRest())
    this._setSummonAnswersHeight = setHeight
    const apply = (next: number): void => {
      this._summonAnswersHeight = next
      setHeight(next)
      this._applySummonAnswersHeight(answers, next)
    }
    this._summonSeamDispose = render(
      () =>
        ResizeHandle({
          orientation: 'horizontal',
          pane: 'after',
          ariaLabel: t(
            'terminal.assistant.resizeAria',
            'Resize the assistant against the frozen screen',
          ),
          get value() {
            return height()
          },
          get min() {
            return MIN_SUMMON_ANSWERS_PX
          },
          get max() {
            return summonAnswersCeiling(pane)
          },
          onChange: apply,
          onCommit: apply,
        }),
      seam,
    )
    return seam
  }

  /** The drawer's own 32px header (ALX-3374 / nocx-ti30g): the quiet warning
   *  that the screen is frozen, the `Esc` hint and the kit's `×` that hides
   *  the drawer without stopping the background answer.
   *
   *  It belongs to the STACK, not to the editor: the summon is a surface the
   *  person opens, asks in, hides and reopens, and a header mounted per summon
   *  would re-state a fact the stack never stopped holding. The status dot is
   *  the kit's own — a bare coloured dot is decoration, so StatusDot carries
   *  the meaning in its hidden label.
   *
   *  The header is not a control row: the composer's chrome row keeps only
   *  the path and the agent controls, which is what ended the two parallel
   *  frames with no hierarchy. */
  private _buildSummonHeader(): HTMLElement {
    const header = document.createElement('div')
    header.className = 'nocx-summon-header'

    const status = document.createElement('div')
    status.className = 'nocx-summon-status'
    this._summonHeaderDispose = render(
      () =>
        StatusDot({
          tone: 'warning',
          accessibleName: t('frame.frozen.dot', 'Frozen view'),
          children: createFreezeMarker(),
        }),
      status,
    )

    const actions = document.createElement('div')
    actions.className = 'nocx-summon-actions'
    const escape = document.createElement('span')
    escape.className = 'nocx-summon-escape'
    escape.appendChild(createMeta(['Esc'], { tone: 'dim' }))
    const dismiss = document.createElement('span')
    dismiss.className = 'nocx-freeze-dismiss'
    dismiss.appendChild(
      createIconButton({
        size: 'xs',
        ariaLabel: t(
          'terminal.assistant.closeAria',
          'Close the assistant and return to the program',
        ),
        title: t('terminal.assistant.closeTitle', 'Close the assistant (Esc)'),
        icon: () => iconElement(CloseIcon),
        // CLOSING IS NOT STOPPING (ALX-3364). The × puts the drawer away; a
        // turn still being written keeps streaming into the hidden stack and
        // is there, whole, when the person reopens it. Stopping stays on
        // Escape and the turn's own Stop.
        onClick: () => {
          this.dismissSummonedEditor()
        },
      }),
    )
    actions.append(escape, dismiss)
    header.append(status, actions)
    return header
  }

  /** The height the seam starts from: what the person last dragged to, or
   *  the box the stylesheet is already painting. Measured rather than
   *  restated, so the default has one owner (style.css). */
  private summonAnswersRest(): number {
    const measured = this._summonAnswerList?.getBoundingClientRect().height ?? 0
    return measured > 0 ? measured : DEFAULT_SUMMON_ANSWERS_PX
  }

  /** Both bounds move together: the stylesheet caps the box and the drag
   *  must be able to exceed that cap, so the dragged height owns both. */
  private _applySummonAnswersHeight(answers: HTMLElement, px: number): void {
    answers.style.height = `${px}px`
    answers.style.maxHeight = `${px}px`
    this._syncFrozenScreenBox()
  }

  /** THE SCREEN IS SHORTENED SO THE PANEL CAN STAND ON IT — AND THE SHORTENED
   *  PART IS SCROLLED, NOT COVERED (nocx-hp8p2.6, nocx-qoins).
   *
   *  The summon stack is an overlay by design — the live grid must keep its
   *  size, because resizing it would send the program a SIGWINCH and repaint
   *  the very screen the question is about (this is "ask ABOUT a full-screen
   *  program WITHOUT leaving it"; ask-about-full-screen-program.spec.ts
   *  watches for exactly that resize). So the pane cannot give the assistant
   *  rows by taking them from the terminal.
   *
   *  What CAN move is the frozen photograph, which is DOM of our own. It used
   *  to move by CLIPPING itself — a shorter box with a scrollbar of its own,
   *  so the screen gave ground as the seam was dragged while the live grid
   *  stayed untouched. What that bought in reachability it paid for with a
   *  second vertical bar standing beside the transcript's, and the person
   *  asking a question met two scrollers an inch apart.
   *
   *  So the rows move into the transcript's own flow instead: the live seat is
   *  held at the photograph's height plus the band the panel stands on
   *  (`holdSummonScreen`), `.scrollback-area` — the transcript's one scroller —
   *  scrolls it, and the last row of the frozen screen is reachable above the
   *  panel. Nothing here clips a row and nothing resizes the program. */
  private _syncFrozenScreenBox(): void {
    const view = this._freezeFrameView
    const host = view?.parentElement
    if (!view || !host) return
    const stack = this._summonStack
    if (stack === null) {
      this.scrollback?.holdSummonScreen(null)
      return
    }
    // MEASURED AS AN OVERLAP, not as the stack's own height. The frame is
    // positioned inside the live container, and the stack is positioned
    // against the PANE — in the structured running layout those two boxes do
    // not share a bottom edge, so the stack's height is not how far it
    // reaches into this one. What the photograph must give up is exactly the
    // part of itself the stack stands on.
    const overlap = host.getBoundingClientRect().bottom - stack.getBoundingClientRect().top
    this.scrollback?.holdSummonScreen(this._frozenScreenHeight(view), Math.max(0, overlap))
  }

  /** The frozen photograph's own height: first row's top to last row's bottom.
   *  Two rects rather than a sum — a full screen is fifty rows, and the summon
   *  measures this on every move of the seam. */
  private _frozenScreenHeight(view: HTMLElement): number {
    const rows = view.querySelectorAll<HTMLElement>('.nocx-freeze-frame__row')
    const first = rows[0]
    const last = rows[rows.length - 1]
    if (first === undefined || last === undefined) return 0
    return Math.max(0, last.getBoundingClientRect().bottom - first.getBoundingClientRect().top)
  }

  /** Reparent, never recreate, the editor into the stack's final flex seat. */
  private _placeEditorInSummonStack(editor: CommandEditor): boolean {
    const surface = this._ensureSummonStack()
    if (surface === null) return false
    if (editor.root.parentNode === surface.stack) return true
    const parent = editor.root.parentNode
    if (parent === null) {
      // `_ensureSummonStack` just built the stack; a detached editor means no
      // summon, so it must not outlive this refusal.
      this._removeSummonStackIfEmpty()
      return false
    }
    this._summonEditorHome = { parent, nextSibling: editor.root.nextSibling }
    surface.stack.appendChild(editor.root)
    return true
  }

  /** Put the same editor back at the exact pane-flow seat it left. */
  private _restoreEditorHome(): void {
    const home = this._summonEditorHome
    const root = this.editor?.root
    this._summonEditorHome = null
    if (home === null || root === undefined) return
    const before = home.nextSibling?.parentNode === home.parent ? home.nextSibling : null
    home.parent.insertBefore(root, before)
  }

  private _removeSummonStackIfEmpty(): void {
    if (this._summonAnswerList?.childElementCount !== 0) return
    if (this.editor?.root.parentNode === this._summonStack) return
    this._summonSeamDispose?.()
    this._summonSeamDispose = null
    this._setSummonAnswersHeight = null
    this._summonHeaderDispose?.()
    this._summonHeaderDispose = null
    this._summonStackObserver?.disconnect()
    this._summonStackObserver = null
    this._summonStack?.remove()
    this._summonStack = null
    this._summonAnswerList = null
    // No stack, no hidden chat: the chip exists only to reopen one
    // (ALX-3364).
    this._summonHidden = false
    this._clearSummonChip()
  }

  /** Return the newest answer still owned by the summon list and not yet
   *  terminal. A cleared scrollback block may leave a stale record in this
   *  list until the next lifecycle reconciliation; a detached answer cannot
   *  own the keyboard or keep a summon alive. */
  private _newestActiveSummonedAnswer(): (typeof this._summonedAnswers)[number] | null {
    for (let i = this._summonedAnswers.length - 1; i >= 0; i -= 1) {
      const answer = this._summonedAnswers[i]
      if (!answer.terminal && answer.el.parentElement === this._summonAnswerList) return answer
    }
    return null
  }

  private _currentSummonedAnswer(): HTMLElement | null {
    return this._newestActiveSummonedAnswer()?.el ?? null
  }

  /** Whether answers of the running command are held by the overlay stack,
   *  visible (the summon is up) or hidden behind its chip (ALX-3364). One
   *  predicate for both, because the stack keeps the same nodes either way and
   *  a second derivation would drift at exactly the moment a turn lands. */
  private _ownsSummonStack(): boolean {
    return this._summoned || this._summonHidden
  }

  /** Stop the newest active summoned turn, then thaw its presentation.
   *
   * The action is the exact object the answer's menu and its header's `□`
   * received. Its own single owner reserves the cancellation (a pre-ack turn
   * included) and refuses a repeat in silence — so this asks nothing of it
   * before calling, and a person putting the panel away never leaves a turn
   * running behind a closed panel while believing they stopped it
   * (ALX-3359, 2026-12-09). This method also returns whether anything was
   * dismissed, so Escape falls through when it was not. */
  private stopCurrentSummonedAnswerAndDismiss(): boolean {
    if (!this._summoned) return false
    const answer = this._newestActiveSummonedAnswer()
    // A newer pre-ack or already-stopping turn still owns Escape. Never fall
    // through and cancel an older conversation the person did not aim at.
    answer?.running?.stop()
    return this.dismissSummonedEditor()
  }
  /** Stop the answer being written outside a summon, if there is one. The
   *  action is the exact object its ⋮ menu and its header's `□` received, so
   *  its own guard owns the turn's terminal state and repeat-stop idempotence
   *  — the same contract the summoned path relies on. */
  private stopLiveAnswer(): boolean {
    const live = this._liveAnswer
    if (live === null || !live.running.isActive(live.el)) return false
    live.running.stop()
    return true
  }

  private readonly _inspectAgentStep = (step: StepInspection): void => {
    this.hooks.onInspectStep?.({
      ...step,
      holdReaderPlace: (mutate) => {
        this._mutateSummonAnswers(() => {
          if (this.scrollback) this.scrollback.holdReaderPlace(mutate)
          else mutate()
        })
      },
    })
  }

  /** Keep the current answer tail visible only while the person was already
   * following it. The stack's nested answer list is the actual scroller; the
   * outer scrollback cannot move content inside this absolute surface.
   *
   * "Was already following it" is _summonTail's to answer, not this method's:
   * a nested absolute surface can be measured mid-layout, and a fresh
   * derivation reads its own zero viewport as the reader having walked away
   * (nocx-yfpxl). */
  private _mutateSummonAnswers<T>(mutation: () => T): T {
    const list = this._summonAnswerList
    if (list === null) return mutation()
    return this._summonTail.mutateFollowingTail(list, mutation)
  }

  private _terminalizeSummonedAnswer(answer: HTMLElement): void {
    const owned = this._summonedAnswers.find((candidate) => candidate.el === answer)
    if (owned === undefined || owned.terminal) return
    owned.terminal = true
    // The close is the authoritative terminal seam. Returning the composer
    // from here avoids deriving completion from text, time, or DOM classes.
    // A HIDDEN chat keeps its finished turn where it is (ALX-3364): the
    // conversation belongs to the command, and the command is still running.
    // Seating it here is exactly what poured one answer under a live program
    // while the rest of the chat waited behind the chip.
    if (this._summoned) this._syncLifecycleOwnership()
    else if (this._summonHidden && this.hasRunningCommand()) this._renderSummonChip()
    else this._seatSummonedAnswers()
  }

  /** AgentInputTarget removes a refused handle before reporting the refusal.
   * Drop exactly those detached provisional nodes: another ask may already be
   * accepted in the same pre-ack window and must keep its own answer. */
  private _discardRefusedSummonedAnswer(): void {
    const list = this._summonAnswerList
    const before = this._summonedAnswers.length
    this._summonedAnswers = this._summonedAnswers.filter(
      (answer) => answer.el.parentElement === list,
    )
    if (this._summonedAnswers.length === before) return
    if (this._summoned) this._syncLifecycleOwnership()
    else if (this._summonHidden) this._renderSummonChip()
  }

  /** Dismiss a summoned editor: the keys go back to the process (nocx-92gfl).
   *
   *  The DRAFT IS LEFT ALONE. The caller decides whether Escape first stops
   *  an active answer; this method owns only the existing presentation unwind
   *  and therefore remains the dismiss-only path for a settled or absent turn.
   *
   *  Returns whether anything was dismissed, so Escape falls through to the
   *  ordinary editor clear when it was not. */
  private dismissSummonedEditor(): boolean {
    if (!this._summoned) return false
    this._putSummonAway()
    // Escape is the discoverable hand-back gesture. Read-only state alone
    // does not route the next physical key: focus can remain on the hidden
    // CodeMirror content or an answer control, where q reaches nothing.
    if (this.hasRunningCommand()) this.takeKeyboardToGrid()
    return true
  }

  /** Close the overlay and decide what becomes of the turns it held: a
   *  running command keeps them behind the chip, a finished one seats them.
   *  One owner for that decision, because the key, the × and the program's
   *  own thaw all leave the same state and must leave it the same way. */
  private _putSummonAway(): void {
    if (!this._summoned) return
    // Through _endSummon, which is the ONE place a summon is unwound —
    // dismissing it and outliving it are two exits from the same state and
    // must leave the pane in the same condition. Clearing the flag here
    // instead left the target on Ask after an Escape: the person put the box
    // away, the command finished, the prompt came back wearing a mode
    // nobody had chosen, and their next Enter went to the model. Caught by
    // the e2e, because no unit followed a dismissal past the command's end.
    if (this._keepsHiddenChat()) this._concealSummon()
    else {
      this._endSummonAndSeatAnswers()
      this._syncLifecycleOwnership()
    }
  }

  /** Whether closing the overlay must leave the chat whole behind its chip
   *  rather than seat it under the command (ALX-3364). Both conditions are
   *  load-bearing: a finished command is the moment the transcript belongs in
   *  the feed, and an empty chat has nothing to preserve. */
  private _keepsHiddenChat(): boolean {
    return this.hasRunningCommand() && this._summonedAnswers.length > 0
  }

  /** Put the overlay away and hide the chat with it, keeping every turn for
   *  the command still running under it. The one way out that does not lose
   *  the conversation and does not pour it into the live feed. */
  private _concealSummon(): void {
    this._endSummon()
    this._summonHidden = true
    if (this._summonStack !== null) this._summonStack.dataset.concealed = 'true'
    this._syncLifecycleOwnership()
    this._renderSummonChip()
  }

  /** Open the hidden chat again — the same stack, the same answers, the same
   *  order. Pressing Cmd/Ctrl+Enter from the grid reaches the ordinary summon
   *  path instead; this is the chip's gesture, and it shares that path rather
   *  than owning a second way in. */
  private revealSummonedChat(): void {
    if (!this._summonHidden) return
    void this.summonEditor(this.canSummonEditor())
  }

  /** The compact marker of a chat the running command is holding, placed
   *  first in that command's own header (ALX-3374 / nocx-ti30g). It says how
   *  much conversation is waiting, that the answer is still being written, or
   *  that it failed; the kit's chip Button owns the look and this wrapper owns
   *  the place.
   *
   *  Three states, one control: the running command's header is where a person
   *  is already looking, it stays put in both screen modes, and its
   *  `[data-block-control]` buttons are the ones Alt+F10 already cycles — so
   *  the way back into a hidden chat needs no surface of its own. */
  private _renderSummonChip(): void {
    if (!this._summonHidden || this._summonedAnswers.length === 0) {
      this._clearSummonChip()
      return
    }
    const header = this._summonHeaderRight()
    if (header === null) {
      this._clearSummonChip()
      return
    }
    // A block can be replaced under the same record (a frozen frame, a
    // replayed history row); a chip left in the old header is gone from the
    // product but still in this field.
    if (this._summonChip !== null && this._summonChip.parentElement !== header) {
      this._clearSummonChip()
    }
    const thinking = this._currentSummonedAnswer() !== null
    const failed =
      !thinking &&
      this._summonedAnswers[this._summonedAnswers.length - 1]?.el.dataset.outcome === 'failure'
    const state = thinking ? 'thinking' : failed ? 'error' : `count:${this._summonedAnswers.length}`
    if (this._summonChip !== null && this._summonChipState === state) return
    // The FACT is the label and never yields; the state WORD is the suffix and
    // yields when the row is narrow (button.css), which is the spec's 390px
    // column: `[Spinner] Chat`, and `Chat · 2` keeps its count because a count
    // is the fact. Composing the two here — rather than one finished string —
    // keeps the whole sentence as the visible and accessible name at every
    // width it is shown at, so `aria-label` has nothing to overwrite: the
    // hint below is a DESCRIPTION (`title`), not a second name.
    const fact =
      thinking || failed
        ? t('terminal.assistant.hiddenChatFact', 'Chat')
        : tPlural('terminal.assistant.hiddenChat', this._summonedAnswers.length, 'Chat · {count}')
    const suffix = thinking
      ? t('terminal.assistant.hiddenChatThinkingSuffix', 'thinking')
      : failed
        ? t('terminal.assistant.hiddenChatErrorSuffix', 'error')
        : ''
    const title = failed
      ? t('terminal.assistant.hiddenChatErrorTitle', 'Assistant error — open chat (⌘/Ctrl+Enter)')
      : t(
          'terminal.assistant.hiddenChatTitle',
          'Open the assistant chat for this command (⌘/Ctrl+Enter)',
        )
    const control = this._summonChipButton ?? this._createSummonChipButton()
    control.dataset.tone = failed ? 'danger' : 'accent'
    control.title = title
    const label = document.createElement('span')
    label.className = 'ui-button__label'
    label.textContent = fact
    if (suffix !== '') {
      const tail = document.createElement('span')
      tail.className = 'ui-button__suffix'
      tail.textContent = ` · ${suffix}`
      label.append(tail)
    }
    // The leading glyph is the state's too, and it is rebuilt WITH the label:
    // the button is the node that must survive, not its contents.
    const lead = thinking
      ? createSpinner({ label: `${fact} · ${suffix}`, size: 'sm' })
      : failed
        ? iconElement(AlertTriangleIcon)
        : null
    control.replaceChildren(...(lead === null ? [label] : [lead, label]))
    if (this._summonChip === null) {
      const host = document.createElement('div')
      host.className = 'nocx-summon-chip'
      header.insertBefore(host, header.firstChild)
      host.append(control)
      this._summonChip = host
    }
    this._summonChipState = state
  }

  /** The chip's Button, created once: `[data-block-control]` puts it in the
   *  header's Alt+F10 navigation, and keeping the element — never a fresh one
   *  per state — is what lets that focus survive the answer it reports on. */
  private _createSummonChipButton(): HTMLButtonElement {
    const control = createButton({
      label: '',
      variant: 'chip',
      size: 'sm',
      onClick: () => this.revealSummonedChat(),
    })
    // The click-target guard that keeps a control's press out of the block's
    // selection and the header's control navigation are the same shared
    // attribute.
    control.setAttribute('data-block-control', 'summon-chat')
    this._summonChipButton = control
    return control
  }

  /** The running command's right-hand control group, wherever the controller
   *  is currently holding the header. In fullscreen (alternate-screen) mode a
   *  running block's header is BORROWED out of the block and seated by the
   *  live region, while `record.header` keeps pointing at the same node
   *  (ADR-3kqrem7v); looking only inside `el` would put the chip in a header
   *  the block no longer holds. */
  private _summonHeaderRight(): HTMLElement | null {
    const command = this._summonedCommand
    if (command === null) return null
    const borrowed = command.header?.querySelector<HTMLElement>(':scope > .cmd-header-right')
    if (borrowed !== null && borrowed !== undefined) return borrowed
    return command.el.querySelector<HTMLElement>(':scope > .cmd-header > .cmd-header-right')
  }

  private _clearSummonChip(): void {
    this._summonChip?.remove()
    this._summonChip = null
    this._summonChipButton = null
    this._summonChipState = null
  }

  /** Move every existing turn node from the answer stack to consecutive seats
   * after the command it describes. Reparenting, rather than rebuilding, keeps
   * each streaming AnswerBody and ledger identity intact. */
  private _seatSummonedAnswers(): void {
    const command = this._summonedCommand
    // Whatever happens below, a seated chat is no longer the hidden one: the
    // chip and the flag go with the seats, or the next command's chat would
    // open a stack nobody can see (ALX-3364).
    this._summonHidden = false
    this._clearSummonChip()
    if (this._summonStack !== null) delete this._summonStack.dataset.concealed
    if (this._summonedAnswers.length === 0) {
      this._summonedCommand = null
      this._removeSummonStackIfEmpty()
      return
    }
    const parent = command?.el.parentElement ?? null
    if (command === null || parent === null) {
      // Clear/reset can remove the running command before its terminal fact.
      // Its overlay answers belong to that command and must not be resurrected
      // by a later summon or lifecycle transition.
      for (const answer of this._summonedAnswers) answer.el.remove()
      this._summonedAnswers = []
      this._summonedCommand = null
      this._removeSummonStackIfEmpty()
      return
    }
    const settle = this.scrollback
    const owned = this._summonedAnswers
    const tail = owned[owned.length - 1].el
    // WHICH SCROLLER THE PERSON WAS ACTUALLY READING. While the summon owned
    // the pane, their answers were in the overlay list and the outer
    // scrollback was frozen behind it — so the outer follow sentinel is the
    // wrong witness here, and on WebKit it has reported the reader away from
    // a live end nobody left (nocx-yfpxl). If they were following the answers,
    // the seated tail is what they are still reading.
    const readingAnswerTail = this._summonTail.following
    const followSeatedTail = (): void => {
      if (readingAnswerTail) settle?.scrollToTail()
      else settle?.scrollToBottomIfFollowing()
    }
    // WHAT THE ANSWER SITS AFTER is the command's whole presence, not its
    // element: while the command still runs its output is in the live
    // region, which BlockManager keeps immediately after the block
    // (nocx-hp8p2.8). Anchoring on the element alone seated the reply
    // between `top`'s header and `top`'s own screen.
    const manager = this.scrollback?.blockManager
    const commandTail = manager ? manager.tailOf(command.el) : command.el
    // A LATE TURN SEATS BELOW THE ONES ALREADY IN THE FEED (ALX-3364). The
    // command's tail does not move when a reply is seated after it, so
    // anchoring every seating on the tail put a new turn ABOVE the ones the
    // command already showed — `command → B → A`, the reverse order this task
    // exists to remove — and history restored from the ledger is exactly such
    // a case. The seat is the last turn already standing directly after the
    // command, read from the feed itself rather than remembered beside it, so
    // a restore and a live seat cannot disagree.
    let lastSeat: ChildNode = commandTail
    for (let node = commandTail.nextSibling; node !== null; node = node.nextSibling) {
      if (node.nodeType !== Node.ELEMENT_NODE) continue
      const element = node as Element
      if (!element.matches('.cmd-block[data-block-kind="ask"]')) break
      lastSeat = element
    }
    const seat = () => {
      let anchor: ChildNode = lastSeat.parentNode === parent ? lastSeat : command.el
      for (const answer of owned) {
        parent.insertBefore(answer.el, anchor.nextSibling)
        answer.el.classList.remove('nocx-answer-overlay')
        anchor = answer.el
      }
      // Reparenting extends the scrollback after the command-end settle has
      // already positioned the command. Follow the new answer tail as well,
      // or a long streamed answer remains below the fold.
      followSeatedTail()
      // WebKit can apply the class/style change after this task's scroll
      // height read, so the scroll above can be issued against a scrollHeight
      // that has not grown yet — it then lands short and stays there, which is
      // the measured shape of this failure (nocx-nleo1: the follow sentinel
      // intersecting while atBottom was false, with 57px of overflow at
      // scrollTop 0, and three different scroller states across identical
      // runs).
      //
      // The FIRST ResizeObserver delivery is not the answer either: it carries
      // the box the node has at the moment observation starts, which for a
      // just-reparented node can still be the pre-growth one. So HOLD the tail
      // through the growth instead of scrolling once more — every delivery that
      // reports a new height re-issues the scroll, and it lets go the moment
      // the scroller has actually reached its end — or when a delivery repeats
      // a height, which is the growth having stopped for content that never
      // overflowed at all. Both are observables rather than durations, and
      // both are needed: letting go on the end alone would let go immediately,
      // since a scroller with nothing to scroll is already at it, and holding
      // on past the end would make this a second owner of the scroll position
      // for the whole of a long streamed answer.
      if (settle && typeof ResizeObserver !== 'undefined') {
        let seatedHeight: number | null = null
        const observer = new ResizeObserver((entries) => {
          const height = entries[entries.length - 1]?.contentRect.height ?? seatedHeight ?? 0
          // The first delivery is only a baseline. WebKit may report the
          // overlay box before the reparented answer has grown in flow, while
          // the old scroller is still at its tail; that measurement is not
          // evidence the seated tail has landed.
          const baseline = seatedHeight === null
          const grew = !baseline && height !== seatedHeight
          seatedHeight = height
          followSeatedTail()
          if (!baseline && (!grew || settle.tailReached())) observer.disconnect()
        })
        observer.observe(tail)
      }
    }
    if (settle) settle.settleAround(seat)
    else seat()
    this._summonedAnswers = []
    this._summonedCommand = null
    this._removeSummonStackIfEmpty()
  }

  /** The summon is over — dismissed by Escape, or outlived by the command
   *  it was opened over. Both exits clear the frozen presentation.
   *
   *  Normal exits preserve answer nodes; `_endSummonAndSeatAnswers` immediately
   *  reparents them into scrollback so the program owns the pane again without
   *  losing streamed or settled prose. `discardAnswers` is reserved for
   *  teardown/reset paths that cannot provide a valid command seat.
   *
   *  The target goes back to what the summon displaced ONLY if the draft is
   *  empty. A half-typed question re-pointed at the shell would turn the
   *  person's next Enter into a command they never wrote — the exact reason
   *  the dropped auto-switching design was dropped. */
  private _endSummon(discardAnswers = false): void {
    this._summoned = false
    const restore = this._summonRestoreTargetId
    this._summonRestoreTargetId = null
    this.grantController?.setAutomaticBlock(null)
    this._clearFreezePresentation()
    if (discardAnswers) {
      for (const answer of this._summonedAnswers) answer.el.remove()
      this._summonedAnswers = []
      this._summonedCommand = null
    }
    this._restoreEditorHome()
    this._removeSummonStackIfEmpty()
    if (restore === null || this.editor === null) return
    if (this.editor.getDoc() !== '') return
    if (this.inputTargets?.active().id === restore) return
    this.inputTargets?.setActive(restore)
  }

  /** End the summon while preserving its answers, then seat those exact nodes
   * in scrollback. Escape, a thaw, and a hidden tab all return ownership to
   * the program while its command is still running, so they must use the same
   * reparenting path as normal command completion. */
  private _endSummonAndSeatAnswers(): void {
    this._endSummon()
    this._seatSummonedAnswers()
  }

  /** Remove the static frame, marker, and temporary containing-block style. */
  private _clearFreezePresentation(): void {
    this._setEditorPlacement('inline')
    const frameParent = this._freezeFrameView?.parentElement
    if (frameParent && this._freezeFrameParentPosition !== null) {
      frameParent.style.position = this._freezeFrameParentPosition
    }
    this._freezeFrameParentPosition = null
    // The seat's box goes back to the live rows it was holding room for — the
    // same door that gave it the photograph's height (nocx-qoins). Released
    // before the frame is removed, so no frame is ever painted squashed into
    // the live box on the way out.
    this.scrollback?.holdSummonScreen(null)
    // A ROW MARK MADE IN THE FROZEN SCREEN GOES WITH THE SCREEN
    // (nocx-hp8p2.7). Its span is resolved against the PINNED frame — that
    // is what makes it cost nothing on the wire — so once the pin is gone
    // the span addresses nothing, and a mark that outlived its surface would
    // claim rows the ask could no longer serve.
    const view = this._freezeFrameView
    if (view !== null && this.grantedBlocks.some((grant) => grant.blockEl === view)) {
      this.grantedBlocks = this.grantedBlocks.filter((grant) => grant.blockEl !== view)
      this.grantController?.setBlocks(this.grantedBlocks)
    }
    this._freezeFrameView?.remove()
    this._freezeFrameView = null
    this._pinnedFrame = null
    this._automaticFrameOwner = null
  }

  /** The person's ONE explicit target switch: the caret indicator's click
   *  and the ⌘/Ctrl+Enter chord are the same gesture, and were two copies
   *  of it until this existed (AD-8 — one owner per behaviour). The chord
   *  itself has one recogniser too, a capture listener at the document root
   *  (nocx-a7mw7.6); both gestures end here.
   *
   *  While the editor is summoned over a running command, the chord is
   *  SYMMETRIC: it opened this drawer, so it closes it again (ALX-3364). The
   *  refusal it used to speak — "a new command cannot be started over it" —
   *  was never about the drawer the person was closing, and it left them
   *  pressing the same keys with nothing to show for it. */
  private toggleInputTarget(): void {
    const targets = this.inputTargets
    const current = targets?.active().id
    if (!targets || !current) return
    const next = current === 'shell' ? 'agent' : 'shell'
    if (next === 'shell' && this._summoned) {
      this.dismissSummonedEditor()
      return
    }
    if (next === 'shell') {
      this.clearAutomaticFrozenFrame()
      targets.setActive(next)
      return
    }
    targets.setActive(next)
    const owner = this.automaticAttachmentOwner(true)
    if (owner !== null) {
      this._pendingAutomaticAttachment = null
      void this.captureAutomaticFrozenFrame(owner)
    } else {
      this.clearAutomaticFrozenFrame()
      // The frozen screen is not eligible YET: its prompt boundary may still
      // be in flight, or the repaint that makes it the current screen may be
      // one accepted frame away. Remember which block the person asked over.
      this._pendingAutomaticAttachment = this._lastFrozenBlock
    }
  }

  /** Address a signal to THE ACTIVE BLOCK — the one command running in this
   *  pane — rather than to whatever holds focus (nocx-23rph).
   *
   *  ONE OWNER for both gestures: Ctrl+C from anywhere in the pane, and Stop
   *  on the running block's ⋮ menu. The escalation policy itself belongs to
   *  the backend, where it already lived for the agent's run lease; this
   *  side chooses the INTENT and reports what came back.
   *
   *  Nothing is sent when nothing is running: there is no addressee, and the
   *  wire method's own honest refusal covers the race where the command ends
   *  between the gesture and the call. Every other answer is said out loud —
   *  a Stop that quietly did nothing is worse than one that failed. */
  private signalActiveCommand(signal: SessionSignal['signal']): void {
    // AN INTERRUPT FLUSHES THE HELD COMMANDS (review, round 2). A real tty
    // discards type-ahead on SIGINT, and this gesture is the person saying
    // "not that" — so every command still held for this shell goes with it,
    // whether the gesture came from the block's Stop/Interrupt, the composer,
    // or the grid's Ctrl-C. It is here, at the one owner of interrupt
    // SIGNALS, and not at the callers: a caller that forgot it would leave a
    // withdrawn command runnable at the next prompt (the P1 this fixes).
    // The raw-key form of the same gesture is owned by onSessionIntent.
    this._cancelDeferredShellSubmissions()
    const session = this.session
    // A command is running if EITHER owner says so, and the union is the
    // point: the block manager draws the running block, the lifecycle kernel
    // learns of the open attempt a beat later, and requiring both (as this
    // did) silently refused the gesture in that window — the same defect the
    // block's own Stop carried, and this function's own rule is that a Stop
    // that quietly did nothing is worse than one that failed.
    //
    // The backend is the authority on what is running, and its closed outcome
    // set is spoken below; so the honest answer is the round trip's, never a
    // local guess that drops the gesture.
    const targetBlock = this.scrollback?.blockManager.runningBlock ?? null
    if (session === null || (targetBlock === null && !this.hasRunningCommand())) return
    // The renderer only sends `session.signal` and renders what the backend
    // answers (nocx-6vgu1): no local stop flag is recorded on the block, so
    // the pane that clicked Stop, a second tab, and reconnect/replay all
    // settle from the backend's `signalDelivery` on `lifecycle.changed`.
    void this.sendSessionSignal(session, signal).then(
      (result) => {
        // A SWITCH, AND EXHAUSTIVE ON PURPOSE. The outcome set is closed by
        // the contract and this is the branch the person reads, so a word
        // the server learns to send and this does not must be a type error
        // here rather than a wrong sentence there. The if/else this replaces
        // had `nothing-running` as its fallback, which is the one message
        // that must never be shown by accident: it is exactly the lie the
        // incident was reported as (nocx-7l4ex.12).
        let message: string
        let level: ToastLevel = 'warning'
        switch (result.outcome) {
          case 'delivered':
            if (signal === 'stop') {
              const waiter = targetBlock === null ? undefined : this.agentRuns.get(targetBlock)
              if (waiter) waiter.stopped = true
            }
            return
          case 'held':
            // Accepted for the pending attempt, not yet delivered. The backend
            // reports the final delivery verdict on `lifecycle.changed`
            // (`signalDelivery`), and the block settles from that fact alone.
            level = 'info'
            message = t(
              'terminal.stop.armed',
              'Stop is pending while nocx waits for the command to start.',
            )
            break
          case 'unsupported':
            message =
              'This command is running on the remote host, which nocx cannot signal from here.'
            break
          case 'unreconciled':
            // Deliberately does NOT suggest Ctrl+C: over a group nocx may
            // not kill, Ctrl+C is precisely what the backend just sent, and
            // recommending the gesture that has already failed reads as the
            // app not knowing what it did.
            message =
              'The command is still recorded as running and nocx could not stop it — the program shares the shell it was started from, so stopping it by force would take the shell too. Use the program’s own way out.'
            break
          case 'nothing-running':
            message = 'Nothing is running in this pane any more, so there was nothing to stop.'
            break
          default: {
            const unreachable: never = result.outcome
            log.warn('nocx: session.signal returned an outcome this build does not know', {
              outcome: String(unreachable),
            })
            message = 'nocx could not tell whether the command stopped.'
          }
        }
        showToast({ level, message })
      },
      (err: unknown) => {
        log.warn('nocx: session.signal failed', {
          message: err instanceof Error ? err.message : String(err),
        })
        showToast({
          level: 'danger',
          message: t(
            'terminal.stop.unreached',
            'The command could not be reached, so it may still be running.',
          ),
        })
      },
    )
  }

  /** Insert a vault secret where the user is actually typing (nocx-fk32).
   *  The target is chosen by who owns input, and the difference is the
   *  point:
   *
   *  - The EDITOR owns the prompt: the REFERENCE goes into the draft, never
   *    the value. That is ADR-0021's whole argument — a command carrying a
   *    reference moves to another machine and resolves that machine's
   *    secret, while a command carrying a pasted key is both dead and
   *    dangerous — and the draft already renders it as the secret chip.
   *    Nothing resolves until submit.
   *  - The TERMINAL owns input (a password prompt, an ssh handshake, sudo,
   *    mysql -p): there is no reference machinery on the other side, so the
   *    value is resolved and written to the pty. vault.resolveLine exists
   *    for exactly this — 'the resolved value goes to the caller for the
   *    PTY write and nowhere else'. The newline goes WITH it (owner,
   *    2026-08-10): picking a secret at a password prompt IS the answer to
   *    that prompt, and making the user press Enter afterwards adds a step
   *    to every use to guard a case — the pane not being at a prompt at all
   *    — that the user ruled out the moment they opened the picker.
   *
   *  Nothing here reads the byte stream to decide anything (AD-6): the
   *  question 'who owns input' is answered by inputOwner(), which the
   *  input presentation feeds. Returns what happened, so the caller can say
   *  so — a password prompt echoes nothing, and an insert the user cannot
   *  see is an insert they will do twice. */
  async insertSecret(name: string): Promise<'reference' | 'value' | 'unavailable'> {
    const owner = this.inputOwner()
    const editor = this.editor
    if (owner === 'editor') {
      // owner === 'editor' means the editor is visible (inputOwner's
      // contract); the null check exists for the type, and a missing
      // editor refuses rather than falling through to a different owner
      // (§9.2).
      if (editor === null) return 'unavailable'
      editor.insertText(secretReference(name))
      return 'reference'
    }
    const session = this.session
    const vault = this.vault
    // owner === 'pty' means a session exists (inputOwner's contract); the
    // vault is the secret policy's dependency, checked here rather than in
    // the owner question.
    if (owner !== 'pty' || session === null || vault === null) return 'unavailable'
    const resolved = await vault.resolveLine(secretReference(name))
    // An unresolved name must never be written as literal text: the far
    // side would receive `{{secret:…}}` as the password. resolveLine reports
    // every reference it could not resolve, and this line has exactly one.
    if (resolved.refs.some((r) => !r.resolved)) return 'unavailable'
    // Keep the value and its Return on the single structured-intent route so
    // the runtime remains the only mode-aware encoder. onSessionIntent also
    // preserves the held-window ordering used by ordinary keyboard input.
    if (!this.onSessionIntent({ kind: 'text', payload: resolved.line })) return 'unavailable'
    if (!this.onSessionIntent({ kind: 'key', payload: 'enter' })) return 'unavailable'
    return 'value'
  }

  /** Fire a snippet body where the user is typing — the second policy over
   *  the same inputOwner() derivation insertSecret uses (design §9.2). The
   *  differences are policy, never mode:
   *
   *  - The EDITOR owns the prompt: the text goes into the draft as the
   *    caller resolved it (env/ask at fire time; a {{secret:…}} stays a
   *    reference — the chip decorates it and submit resolves it, §11.1).
   *    NO newline: the user submits with Enter.
   *  - The TERMINAL owns input: {{secret:…}} is resolved through
   *    vault.resolveLine exactly as insertSecret resolves it, and an
   *    unresolved name refuses the whole fire (§11.1). The text then goes
   *    through the engine's paste — bracketed-paste semantics are the
   *    engine's to decide, never hand-wrapped (§9.2). NO newline, ever
   *    (§9.3): firing into a shell does not run the command.
   *  - 'none' is a refusal, never a fallthrough (§9.2): delivering to a
   *    different owner than the surface the user is looking at is the
   *    defect, whichever one wins.
   *
   *  A multi-line body is refused when the destination has not enabled
   *  bracketed paste (mode 2004): a plain newline would be read as Return
   *  and run half the phrase (§9.4). We do not send it and hope, and we do
   *  not silently join the lines. */
  async insertSnippet(text: string): Promise<SnippetFire> {
    const owner = this.inputOwner()
    const editor = this.editor
    if (owner === 'editor') {
      if (editor === null) return { ok: false, reason: 'no-owner' }
      editor.insertText(text)
      return { ok: true, where: 'editor' }
    }
    if (owner === 'none') return { ok: false, reason: 'no-owner' }
    if (text.includes('\n')) {
      // Paste policy follows only a locally accepted backend frame. Its mode
      // bits were captured with the same revision as the visible screen; a
      // client parser mirror would be a second, potentially stale answer.
      if (!(this._cellModel?.current()?.state.bracketedPaste ?? false)) {
        return { ok: false, reason: 'multi-line-no-bracketed-paste' }
      }
    }
    let line = text
    if (hasSecretReference(text)) {
      const vault = this.vault
      if (vault === null) return { ok: false, reason: 'unresolved-secret' }
      // A vault that cannot answer at all — sealed, not wired, the socket
      // gone — is the same outcome for this fire as a name that does not
      // resolve: nothing is written, and the caller is told so. It is
      // caught rather than allowed to propagate because the palette awaits
      // this promise to decide what to render; an exception would leave its
      // panel waiting on one that never settles.
      let resolved
      try {
        resolved = await vault.resolveLine(text)
      } catch (err) {
        log.warn('nocx: snippet fire could not reach the vault', {
          message: err instanceof Error ? err.message : String(err),
        })
        return { ok: false, reason: 'unresolved-secret' }
      }
      const unresolved = resolved.refs.find((r) => !r.resolved)
      if (unresolved !== undefined) {
        return { ok: false, reason: 'unresolved-secret', name: unresolved.name }
      }
      line = resolved.line
    }
    if (!this.onSessionIntent({ kind: 'paste', payload: line })) {
      return { ok: false, reason: 'write-failed' }
    }
    return { ok: true, where: 'pty' }
  }

  /** The grid becomes the keyboard's owner: writable AND focused, in one
   *  step. Both halves or neither — that is the whole rule, and it is here
   *  rather than at each call site because it was split once and the split
   *  is what nocx-yb5y was.
   *
   *  The editor gives the keyboard up SYNCHRONOUSLY at commit (clearDoc →
   *  hide), and a display:none host drops the browser's focus to <body>. So
   *  every path that hides the editor has to hand the keyboard on in the
   *  same step. `setReadOnly(false)` alone did that for writability and left
   *  focus to ride along with the deferred paste — which at a live prompt
   *  waits on the lifecycle.submitAttempt round trip. For that whole round
   *  trip nobody owned the keyboard: keys reached <body> and were gone, with
   *  no editor to show them and no grid to send them. The user typing into a
   *  program already reading stdin lost the letters and kept the Enter, so an
   *  ssh password prompt was answered with an empty line, silently.
   *
   *  Idempotent, deliberately: the deferred `focusGrid` runs this again after
   *  the round trip, and it must be the SAME operation rather than a second
   *  rule about who owns input (AD-8). */
  private takeKeyboardToGrid(): void {
    // THE ELEMENT TAKES THE KEYBOARD (nocx-zg3k3.3.1): it reads the person's
    // keys now and anchors an IME candidate window.
    this._intentInput?.focus()
  }

  private keyboardOnGridOrUnclaimed(): boolean {
    const holder = document.activeElement
    const grid = this._intentInput?.element ?? null
    return holder === null || holder === document.body || holder === grid
  }

  /** The same handoff, one round trip later — where it is a REPAIR and not a
   *  claim (nocx-xn63t.6.37).
   *
   *  The call at commit is unconditional, and it has to be: the editor has
   *  just been emptied and hidden, and a key typed in the gap reaches nobody
   *  (takeKeyboardToGrid). The deferred `focusGrid` is that same window's
   *  repair — nobody owned the keyboard for the whole
   *  lifecycle.submitAttempt round trip — and a repair must not take what
   *  somebody else holds.
   *
   *  Somebody else does hold it. The backend publishes the running fact
   *  BEFORE the RPC response, inside SubmitAttempt, so the row with its
   *  always-visible Stop button is on screen while the answer is still in
   *  flight (see `write`). A person tabbing to that Stop in the window had the
   *  keyboard taken back the instant the answer landed, and on webkit the
   *  button was then not keyboard-reachable at all (CI shard 1, run
   *  39052926672: `stop.focus()` followed by 'inactive' for the whole 5 s of
   *  the assertion).
   *
   *  <body> — or the grid itself, which is what "idempotent" was ever about —
   *  is exactly the state this repair exists for. Every other holder is
   *  somebody's, and the intent element's own contract already says so: "a
   *  pane that does not have the keyboard must not take it"
   *  (IntentInput.focus). */
  private takeKeyboardToGridAfterSubmit(): void {
    if (this.keyboardOnGridOrUnclaimed()) this.takeKeyboardToGrid()
  }

  /** Whether a key typed at an UNCLAIMED keyboard belongs to the program
   *  (nocx-1ebrs.66.1.19).
   *
   *  `keyboardOnGridOrUnclaimed` answers WHO holds the keyboard; this answers
   *  whether the pane may ACT on it — the ownership half of the adoption rule
   *  whose meaning half stays in IntentInput (AD-8).
   *
   *  The composer is the prompt's owner, so while it is on screen the keys
   *  are the editor's and nothing is adopted here. While it is off screen the
   *  program owns the keyboard, and this pane is entitled to the keys for
   *  exactly the span a submitted command crosses: the submit window, whose
   *  intents are held behind the command, and the command's own run. A REPAIR
   *  CANNOT COVER THAT SPAN — `takeKeyboardToGridAfterSubmit` re-takes the
   *  focus at the running fact, but the focus-losing DOM operation (a
   *  display:none host, the live region's move) can land after it, and no
   *  further fact comes to repair anything. Adopting the keys is what does
   *  not depend on winning that race.
   *
   *  Overlays keep their own keyboard (ui/overlay/stack), and an inactive tab
   *  is not addressed at all.
   *
   *  TWO CHORDS ARE NOT THE PROGRAM'S HERE, because the pane answers for them
   *  from ANY focus: Ctrl+C is addressed to the running block by
   *  `_globalKeydown`, and a Meta chord is the platform's (the copy chord, the
   *  browser's own paste and edit gestures). One of those arriving unprevented
   *  is a DECISION, not a gap — Ctrl+C over a live selection is a copy the
   *  pane deliberately left to the browser — and reading it here would make
   *  the program the second owner of one keystroke (AGENTS.md). Every other
   *  Ctrl chord is the terminal's, exactly as it is when the grid has focus. */
  private adoptsUnclaimedKeys(e: KeyboardEvent): boolean {
    if (!this._active) return false
    if (hasOpenOverlays()) return false
    if (this.editor?.isVisible !== false) return false
    if (e.metaKey) return false
    if (e.ctrlKey && !e.altKey && !e.shiftKey && (e.key === 'c' || e.key === 'C')) return false
    return this._heldRaw !== null || this._submittedAwaitingStart || this.hasRunningCommand()
  }

  /** Raw bytes the grid produced after the keyboard changed hands but before
   *  the submitted command reached the pty — null when nothing is in flight,
   *  which is the ordinary state.
   *
   *  ADR-0024 §5 puts the lifecycle.submitAttempt round trip BETWEEN the
   *  editor's commit and the pty write, and that is deliberate: the attempt
   *  must open before the bytes that can cause the shell's own start. The
   *  keyboard, meanwhile, changes hands synchronously at commit — it has to,
   *  or the keys typed into the gap reach nobody. So there is a real window
   *  in which the grid owns the keyboard and the command it follows has not
   *  been sent, and bytes crossing it would arrive at the pty AHEAD of the
   *  command. Measured: `hello\r` reaching the shell before `read x; …\r`,
   *  which runs `hello` as a command and leaves `read` waiting for a line
   *  nobody typed.
   *
   *  Since nocx-xn63t.6.12 it also carries whether a Ctrl-C arrived in the
   *  window, which cancels the submission rather than flushing the interrupt
   *  behind it (see HeldWindow, and onSessionIntent, which arms this). */
  private get _heldRaw(): HeldWindow | null {
    return this._bind.heldRaw
  }

  private set _heldRaw(window: HeldWindow | null) {
    this._bind.heldRaw = window
  }

  /** A person's submitted command has been handed to the pty queue and its
   *  running fact has not been applied yet (nocx-atpw5.1.20).
   *
   *  `_heldRaw` covers the window BEFORE that write: the keys belong after
   *  the command and wait here for it. It covers nothing after the write —
   *  the window is taken, the command is on the queue — and `hasRunningCommand`
   *  covers nothing until the lifecycle fact the runtime sends behind the
   *  bytes is applied to this pane. Between the two is a real interval in
   *  which the command is ahead of every key and nobody says so: a keyboard
   *  dropped by the same DOM operations 66.1.19 names refuses the keys as
   *  unclaimed, the letters are lost and the Enter that follows the fact is
   *  kept, so the program reading stdin is answered with an empty line. This
   *  is the statement that interval needs, and it is cleared at the fact that
   *  makes the command the running owner. */
  private get _submittedAwaitingStart(): boolean {
    return this._bind.submittedAwaitingStart
  }

  private set _submittedAwaitingStart(value: boolean) {
    this._bind.submittedAwaitingStart = value
  }

  /** The submitted command's departure (ADR-tqjt5rkk): armed by the person's
   *  shell submit and settled by the command's completion, by the grace's own
   *  deadline, by the prompt that follows it, or by the alternate screen.
   *
   *  While it is armed the composer's box is DRAWN but owns no keys
   *  (`editor.isVisible` is false; the grid holds them), so a lifecycle fact
   *  that reports "not at a prompt" — the running fact, one round trip later —
   *  must not take the box down on its own.
   *
   *  `phase` is which wait is running. `measuring` is the 40 ms from the
   *  submit on THIS RENDERER'S clock: a command that has not completed by then
   *  is still running as far as the person can see, and the box leaves. A
   *  completion that arrives inside it settles the departure on the block's own
   *  length — `awaiting-prompt` is that completion being quick, with the box
   *  kept and the prompt mark awaited under the backstop.
   *
   *  `attemptId` names the attempt this departure is about, taken from the
   *  first running fact: the grid owns the keys while the box waits, so a
   *  command typed there can start and complete inside the same window, and its
   *  completion decides nothing here. */
  private _departure: {
    timer: ReturnType<typeof setTimeout>
    phase: 'measuring' | 'awaiting-prompt'
    attemptId: string | null
  } | null = null

  /** The pane's input element (nocx-zg3k3.3.1): a real focusable textarea that
   *  the keyboard, the IME and the focus are read from, and whose position
   *  follows the caret the painter draws. Null until mount, and again after
   *  dispose — the pane outlives no element. */
  private _intentInput: IntentInput | null = null

  /** One thing a person did, on its way to the session.
   *
   *  THE HELD WINDOW IS THE SAME WINDOW IT ALWAYS WAS (see _heldRaw): between a
   *  submit and the command's own bytes reaching the pty, what follows the
   *  submit belongs AFTER it, and a Ctrl-C in that window cancels it. It is
   *  expressed in INTENTS now, so the interrupt is the key the person pressed
   *  rather than a byte found inside a string, and what is held is delivered as
   *  intent instead of raw bytes (nocx-zg3k3.3.1).
   *
   *  The old byte handler also delivered what FOLLOWED an interrupt inside the
   *  same read; there is no "same read" here — every intent is one act, so
   *  whatever the person does next arrives on its own and is delivered on its
   *  own. That was the point of the tail, and it is preserved by construction. */
  private onSessionIntent(intent: SessionIntent): boolean {
    // A PRESS ON THE LIVE GRID THAT BECOMES A SELECTION REPORTS NO FOCUS
    // (nocx-wia4w). The press takes the keyboard at once so a repaint cannot
    // lose the next keystroke, but the focus intent to the program waits for
    // the release: a drag selects locally and sends none, while a click emits
    // the report it always did (onSelectionPointerUp).
    if (this._gridPressFocusing && intent.kind === 'focus' && intent.payload === 'in') {
      this._gridPressFocusPending = true
      return true
    }
    // The GRID's way in, and the one that must survive the refusal below: while
    // the shell is proving itself this function drops every keystroke, and a
    // Ctrl-C must still flush what the person typed ahead (see sendIntent for
    // the same rule at the other entry, and signalActiveCommand for the signal
    // form).
    if (intent.kind === 'key' && intent.payload === INTERRUPT_KEY) {
      this._cancelDeferredShellSubmissions()
    }
    // THE SAME GATE AS sendIntent (design §5.8, task 5.1), asked here so a key
    // pressed before the shell exists is HELD rather than refused by a missing
    // handle. A dropped connection returns false and the head is the notice.
    if (this._typedSSHOpening && this._heldRaw) {
      if (intent.kind === 'key' && intent.payload === INTERRUPT_KEY) {
        return this.sendInterrupt(intent)
      }
      const state = this._connectionStore.current()?.observation?.transport.state
      if (this._heldRaw.cancelled || state === 'waiting_person' || state === 'failed') return false
      this._heldRaw.keys.push(intent)
      return true
    }
    const gate = this._connectionGate()
    if (gate === 'hold') {
      this._heldTypeAhead.push(intent)
      return true
    }
    if (gate === 'drop') return false
    if (!this._hasUsableSession) return false
    // A restored startup draft remains the shell input owner until it is
    // submitted or cleared. A grid click must not bypass that draft.
    if (
      this.editor?.isVisible &&
      this._restoredShellDraft() &&
      (intent.kind === 'key' || intent.kind === 'text' || intent.kind === 'paste')
    ) {
      this.bounceFocusToEditor()
      return false
    }
    if (isAwaitingIntegration(this._integration, this._awaitsIntegration)) return false
    // INPUT ENDS A LIVE SELECTION (nocx-1ebrs.19). A key, committed text or a
    // paste is what makes a full-screen program redraw the screen the person
    // had selected from, so the highlight is over the moment it is SENT —
    // waiting for the redraw to prove it leaves a highlight naming text that is
    // already gone, and the selection is the copy source.
    //
    // SENT is the word, hence the guard above: an intent this pane refuses
    // reaches no program and redraws nothing.
    //
    // And what a drag in progress does with a key is the GESTURE's answer, not
    // this one (`dismiss`): a range the person is still choosing is copied at
    // the release, so ending it here would copy nothing — measured by
    // e2e/live-to-card-joined.spec.ts, which types into a running program
    // between the press and the release.
    if (intent.kind === 'key' || intent.kind === 'text' || intent.kind === 'paste') {
      this._selectionGesture?.dismiss()
      // The grid cursor holds still while input arrives (nocx-1ebrs.37),
      // the phase rule the composer's caret already follows (nocx-1ebrs.31).
      this._painter?.noteInput()
    }
    const held = this._heldRaw
    if (held !== null && !held.cancelled) {
      if (intent.kind === 'key' && intent.payload === INTERRUPT_KEY) {
        // The interrupt discards the line it interrupts, which is every intent
        // held in this window: they are the pending line, and a terminal with
        // ISIG set flushes the input it has not read yet. The interrupt itself
        // is NOT sent — the command is not to run, so there is nothing at the
        // pty for it to mean (nocx-xn63t.6.12), and the shell's own Ctrl-C
        // arrives as a fresh intent once this window is gone.
        held.keys = []
        held.cancelled = true
        return true
      }
      held.keys.push(intent)
      return true
    }
    return this.sendIntent(intent)
  }

  /** Hand one intent to the session in order, or hold/drop it at the
   *  connection gate. A failed RPC is handled by drainSessionCallQueue. */
  private sendIntent(intent: SessionIntent): boolean {
    // AN INTERRUPT FLUSHES THE HELD COMMANDS (review rounds 2 and 9). A real
    // tty discards type-ahead on SIGINT, and every Ctrl-C the person makes
    // passes THIS function, whichever surface produced it: the grid's key
    // arrives through onSessionIntent, the composer's through its cancel
    // action. The rule is asked FIRST — before the attachment and session
    // checks — because a reconnect has no session at all, and returning there
    // left an already-accepted command queued to run in the replacement (the
    // P1 of review round 9): with no session the key is not sent, but the
    // queue is still dropped. The SIGNAL form of the gesture (the block's
    // Stop/Interrupt) is signalActiveCommand's.
    if (intent.kind === 'key' && intent.payload === INTERRUPT_KEY) {
      this._cancelDeferredShellSubmissions()
      // AND IT DOES NOT TRAVEL THROUGH THE QUEUE AT ALL (nocx-evj4b.1.12).
      // Whatever the queue is doing — a presentation in flight, a retry
      // waiting, a second intent queued behind the first — the person ending
      // what is running is sent NOW, and everything they typed before it is
      // marked cancelled and dropped: type-ahead a tty discards on SIGINT.
      // Chasing the windows instead (release the wait, hope the next busy
      // answer ends) left two races, so there is no window left to chase.
      return this.sendInterrupt(intent)
    }
    // THE CONNECTION GATE (task 5.1, design §5.8): a pane sends nothing into a
    // connection that is not usable. Before the first shell, keys are HELD;
    // while a person is being asked for something, or after the connection
    // failed, they are DROPPED and the head is the one notice. The old path
    // sent them anyway and raised a danger toast per refused keystroke — the
    // flood the owner saw on 2026-11-13.
    const gate = this._connectionGate()
    if (gate === 'hold' && this._typedSSH !== null) {
      this._heldTypeAhead.push(intent)
      return true
    }
    if (gate === 'drop') return false
    const session = this.session
    if (!session) return false
    const tail = this._sessionCallQueue[this._sessionCallQueue.length - 1]
    if (
      intent.kind === 'text' &&
      tail?.type === 'intent' &&
      tail.session === session &&
      tail.intent.kind === 'text'
    ) {
      this._sessionCallQueue[this._sessionCallQueue.length - 1] = {
        type: 'intent',
        session,
        intent: { kind: 'text', payload: tail.intent.payload + intent.payload },
      }
    } else {
      if (intent.kind === 'mouse')
        discardReversedWheelSteps(this._sessionCallQueue, session, intent.payload)
      this._sessionCallQueue.push({ type: 'intent', session, intent })
    }
    void this.drainSessionCallQueue()
    return true
  }

  /** Send the person's interrupt on its own path, never through the intent
   *  queue (nocx-evj4b.1.12).
   *
   *  Both halves are one act and happen together: every intent queued or in
   *  flight before this moment is MARKED CANCELLED (the handle's epoch check
   *  ends it at its next decision, and its next busy answer never retries), and
   *  the key is presented at once. What is dropped is type-ahead a tty discards
   *  when SIGINT arrives; what is not dropped is the interrupt, which is why it
   *  cannot be held behind any wait. */
  private sendInterrupt(intent: SessionIntent): boolean {
    this._heldTypeAhead = []
    if (this._typedSSHOpening && this._heldRaw) {
      this._heldRaw.keys = []
      this._heldRaw.cancelled = true
      this._typedSSHOpening.abort()
      return true
    }
    this._discardQueuedIntents()
    const session = this.session
    if (!this._hasUsableSession || !session) return false
    session.cancelPendingIntents()
    void session.intent(intent.kind, intent.payload).catch((err: unknown) => {
      log.warn('nocx: the interrupt did not reach the session', { error: String(err) })
    })
    return true
  }

  /** Address a signal to the running command on its own path: no queue, and
   *  every intent queued or in flight before it is cancelled first
   *  (nocx-evj4b.1.12). The old rule kept an interrupt behind the pointer
   *  intents already received — and a serial queue with a retry that has no
   *  attempt bound turned "behind" into "possibly never". A tty discards the
   *  type-ahead SIGINT finds, and dropping it is the same semantics as the key
   *  form. */
  private sendSessionSignal(
    session: SessionHandle,
    signal: SessionSignal['signal'],
  ): Promise<Awaited<ReturnType<SessionHandle['signal']>>> {
    this._discardQueuedIntents()
    session.cancelPendingIntents()
    return session.signal(signal)
  }

  /** Drop every intent this pane queued but has not presented yet. The one in
   *  flight is not in the queue — cancelPendingIntents stamps it, and it ends
   *  when its answer arrives. */
  private _discardQueuedIntents(): void {
    this._sessionCallEpoch++
    this._bind.callHeld = false
    this._sessionCallQueue.length = 0
  }

  private _discardFailedSessionInput(refusal?: string): void {
    this._discardQueuedIntents()
    // THE HEAD IS THE NOTICE FOR A CONNECTION THAT IS NOT USABLE (task 5.1):
    // input to a pane the backend has declared gone is gated before it is
    // sent, and a refusal that still arrives is reported once — not once per
    // keystroke, which is what buried the window on 2026-11-13.
    if (this._connectionGate() !== 'send' || this._connectionCondition === 'lost') return
    if (this._inputRefusalAnnounced) return
    this._inputRefusalAnnounced = true
    const message =
      refusal === 'commit_deadline'
        ? t(
            'terminal.input.expired',
            'Terminal input expired before it could be sent. Remaining queued input was discarded.',
          )
        : refusal !== undefined
          ? t(
              'terminal.input.refused',
              'Input was refused ({error}). Remaining queued input was discarded.',
              { error: refusal },
            )
          : t(
              'terminal.input.uncertain',
              'Input may not have reached the shell. It will not be sent again. Remaining queued input was discarded; check the shell before submitting another command.',
            )
    showToast({ message, level: 'danger' })
  }

  private async drainSessionCallQueue(): Promise<void> {
    if (this._sessionCallSending || this._bind.callHeld) return
    this._sessionCallSending = true
    const queue = this._sessionCallQueue
    const epoch = this._sessionCallEpoch
    const bind = this._bind
    try {
      while (
        queue === this._sessionCallQueue &&
        epoch === this._sessionCallEpoch &&
        queue.length > 0
      ) {
        // A GATE THAT CLOSED WHILE AN ANSWER WAS OUTSTANDING (task 5.1's
        // ordering defect): the drain must stop here, not present what was
        // queued behind it.
        const gate = this._connectionGate()
        if (gate === 'hold') return
        if (gate === 'drop') {
          this._discardQueuedIntents()
          return
        }
        const call = queue.shift()!
        const attachmentRevision = bind.attachmentRevision
        try {
          const result =
            call.intent.kind === 'paste' && call.intent.framing === 'bare'
              ? await call.session.intent(call.intent.kind, call.intent.payload, 'bare')
              : await call.session.intent(call.intent.kind, call.intent.payload)
          if (queue !== this._sessionCallQueue || epoch !== this._sessionCallEpoch) return
          // SessionHandle owns retries. Only execution of its final result
          // permits dependent input (in particular the submit's Enter).
          if (result.state !== 'executed') {
            if (call.intent.kind === 'focus') continue
            this._discardFailedSessionInput(
              result.state === 'refused' ? (result.refusal?.cause ?? 'unknown') : undefined,
            )
            log.warn('nocx: session input did not execute; queued input discarded', {
              state: result.state,
              bytesWritten: result.bytesWritten,
            })
            return
          }
        } catch (err: unknown) {
          // An interrupt or a replacement bind has already discarded this input.
          if (queue !== this._sessionCallQueue || epoch !== this._sessionCallEpoch) return
          // Focus reports carry no command content. Losing an earlier report
          // cannot make a later, still-unsent submit uncertain.
          if (call.intent.kind === 'focus') {
            log.warn('nocx: session focus report failed', { error: String(err) })
            continue
          }
          if (err instanceof SessionNotAttachedError) {
            // This local refusal proves the intent was never dispatched.
            // Keep its order and wait for this handle's attachment, not for
            // a transport observation that says nothing about the renderer.
            queue.unshift(call)
            bind.callHeld = bind.attachmentRevision === attachmentRevision
            return
          }
          // A lost answer does not prove the bytes were not written. Never
          // replay it, and never send the Enter left behind by a failed paste.
          // Discard queued type-ahead too: it depends on an uncertain shell line.
          this._discardFailedSessionInput(err instanceof RpcError ? err.message : undefined)
          log.warn('nocx: session input failed; queued input discarded', { error: String(err) })
          return
        }
      }
    } finally {
      this._sessionCallSending = false
      if (
        this._sessionCallQueue.length > 0 &&
        !this._bind.callHeld &&
        this._connectionGate() === 'send'
      ) {
        void this.drainSessionCallQueue()
      }
    }
  }

  /** Start holding, and hand back the window being held in: from here until
   *  takeHeldWindow, the pane's input queue.
   *
   *  A second submit inside the window JOINS the existing one — the order is
   *  the invariant, and re-arming would publish the earlier queue twice — so
   *  the window belongs to the pane, not to a submission, and every submit
   *  waiting on it shares one cancellation. The caller keeps the object it is
   *  handed rather than re-reading the field later: another submission can
   *  take the queue in between, and what it took must not answer for this
   *  one. */
  private holdRawUntilSubmitted(): HeldWindow {
    this._heldRaw ??= { keys: [], cancelled: false }
    return this._heldRaw
  }

  /** Stop holding and hand back what was held, for the caller to send after
   *  the command. Detaching and flushing are two steps on purpose — the
   *  command's own bytes travel between them (see `write`).
   *
   *  ONE take, with the keys and the cancellation in it together: they are
   *  facts about the same window, and two reads could let a Ctrl-C land
   *  between them and be missed by the write it was meant to stop.
   *
   *  The attempt RPC settles this window. A write flushes its held input
   *  after the command, and a lost reply discards that input with the write. */
  private takeHeldWindow(): HeldWindow | null {
    const held = this._heldRaw
    this._heldRaw = null
    return held
  }

  private enterNativeMode(): void {
    this.nativeMode = true
    this._endDeparture()
    this.editor?.hide()
    this.takeKeyboardToGrid()
    this.onSessionIntent({ kind: 'text', payload: NATIVE_RESTORE_COMMAND })
    this.onSessionIntent({ kind: 'key', payload: 'enter' })
    this._updateCapability()
  }

  /** Arm the submitted command's departure (ADR-tqjt5rkk): the box keeps its
   *  place until the command reports its own length, the prompt comes back, or
   *  the bound in `ms` passes.
   *
   *  Armed by the person's shell submit — the one action that hands the keys
   *  over — and never by an assistant submission: that lane opens its attempt
   *  without a composer to take down, and nothing about it changed. */
  private _armDeparture(phase: 'measuring' | 'awaiting-prompt', ms: number): void {
    this._endDeparture()
    const timer = setTimeout(() => {
      this._departure = null
      this._takeComposerDown()
    }, ms)
    this._departure = { timer, phase, attemptId: null }
  }

  /** The wait is over, whichever way it ended: the prompt came back (the box
   *  kept its place), the command's own length settled it, or something else
   *  took the box down. */
  private _endDeparture(): void {
    if (this._departure === null) return
    clearTimeout(this._departure.timer)
    this._departure = null
  }

  /** THE DEPARTURE ITSELF — the transition the hand-off used to perform at the
   *  submit. One glided one: the composer's box leaving is what moves the
   *  scrollback, and the ghost carries its ink out (see CommandEditor.hide). */
  private _takeComposerDown(): void {
    const editor = this.editor
    if (editor === null) return
    const sb = this.scrollback
    if (sb) sb.settleAround(() => editor.hide())
    else editor.hide()
  }

  /** A completion that arrived INSIDE the grace: the block's own length
   *  decides (ADR-tqjt5rkk).
   *
   *  The length is the block's, `attemptBlockMs` — the interval the attempt's
   *  two backend timestamps carry, which is also the figure the block's header
   *  prints, so what the block says and what the composer did cannot disagree.
   *  A quick block keeps the box where it is and the prompt mark, a few
   *  milliseconds behind, hands the keyboard back; a block that outlived the
   *  grace takes the box down now. A completion that carries no timestamps at
   *  all is treated as long: a composer the product has no evidence to keep
   *  must not be kept.
   *
   *  A completion delivered AFTER the deadline never reaches this decision —
   *  the grace already took the box down, and the prompt brings it back: the
   *  accepted cost, stated in the record. */
  private _settleDeparture(attempt: ExecutionAttempt): void {
    // The attempt's own length, and the block manager's measurement when the
    // fact carries no timestamps — the same fallback the header takes, so the
    // two still read one number.
    const blockMs =
      attemptBlockMs(attempt) ?? this.scrollback?.blockManager.elapsedCommandMs() ?? null
    this._endDeparture()
    if (blockMs !== null && blockMs < SUBMIT_GRACE_MS) {
      this._armDeparture('awaiting-prompt', PROMPT_BACKSTOP_MS)
      return
    }
    this._takeComposerDown()
  }

  /** The editor owns keys because the lifecycle axis says PromptReady
   *  (ADR-0024 §6): shouldShowEditor reads the axis, and the buffer axis
   *  gates presentation only — it can never restore authority. While the
   *  editor is up the grid is read-only, so keys land in the composed
   *  command, not the (disabled) grid. The native escape is a presentation
   *  latch, not an authority: the user's own choice keeps the editor hidden
   *  even at a kernel-authenticated prompt (the input-router projection),
   *  and only a fresh integration or an explicit switch back shows it. */
  private _syncLifecycleOwnership(): void {
    const editor = this.editor
    if (editor === null) return
    if (!this._hasUsableSession) {
      // A box that was waiting for a submitted command's length has nobody
      // left to wait for: the session it belonged to is gone (ADR-tqjt5rkk).
      this._endDeparture()
      editor.hide()
      return
    }
    // A lifecycle completion can be an intermediate tool result while the
    // assistant is still answering. Keep that turn and its composer together
    // until its terminal closes the overlay's last active answer.
    //
    // A HIDDEN chat is the exception (ALX-3364): the person already put the
    // drawer away, so a still-streaming turn waits no longer than the command
    // does — the conversation takes its seats in the feed in ask order, and
    // the stream goes on in the node that was seated.
    const keepsOverlayForActiveTurn = this._summoned && this._currentSummonedAnswer() !== null
    if (!this.hasRunningCommand() && !keepsOverlayForActiveTurn) {
      // Restore the editor before removing its stack, then seat all answer
      // nodes consecutively after the command.
      if (this._summoned) this._endSummon()
      this._seatSummonedAnswers()
    }
    // Two ways the editor can be on screen, and the difference is who asked:
    // the LIFECYCLE says PromptReady (ADR-0024 §6, the ordinary case), or the
    // PERSON summoned it over a running command (nocx-92gfl). A summoned
    // editor is an overlay even while the alternate-screen program owns the
    // pane; the native latch still gates both because it is the person's own
    // one-way choice.
    const summoned = this._summoned
    // During the integration probe, the terminal grid is replaced by the
    // waiting card but the ordinary composer remains an app-owned draft
    // surface. Its Enter path is held by deferShellSubmissionUntilReady until
    // the authenticated prompt arrives, so no input lands on a raw startup
    // prompt. It stays up until that prompt, not merely until `integrated`
    // (see _awaitsFirstPrompt).
    const startupComposer = this.lifecycle.state.kind === 'native' && this._awaitsFirstPrompt()
    const show =
      (shouldShowEditor(this.lifecycle.state) ||
        summoned ||
        startupComposer ||
        this._restoredShellDraft()) &&
      (summoned || this.lifecycle.buffer === 'normal') &&
      !this.nativeMode
    // The one case in which an authenticated prompt still shows no editor is
    // decided here, from two presentation inputs nothing else reports — so
    // name them, or a hidden editor at PromptReady reads as a lost fact.
    if (!show && shouldShowEditor(this.lifecycle.state)) {
      log.debug('nocx: editor withheld at a ready prompt', {
        sid: this.session?.sessionId,
        buffer: this.lifecycle.buffer,
        nativeMode: this.nativeMode,
      })
    }
    if (show) {
      // THE SHELL IS BACK INSIDE THE WAIT (ADR-tqjt5rkk). The box never left
      // the screen, so there is nothing to restore: calling the departure off
      // is the whole of it, and the show below only hands the keyboard back.
      // A visible composer that kept its place must not be faded in — show()
      // fades only a box that was display:none, so nothing here repaints it.
      this._endDeparture()
      // The composer is back, so no submitted command can still be waiting
      // for its start: a conventional shell may never publish one, and the
      // next prompt is the end of the interval regardless (nocx-atpw5.1.20).
      this._submittedAwaitingStart = false
      if (summoned) {
        // The attribute is set before show/focus and CSS takes the editor out
        // of flow, so this branch never settles or measures the scrollback.
        this._setEditorPlacement('overlay')
        if (!editor.isVisible) editor.show()
      } else {
        // The composer coming BACK is a displacement of its own — the prompt
        // returns, the box re-enters the layout, and the scrollback moves by
        // its height. It is glided; the freeze that precedes it has its own.
        this._setEditorPlacement('inline')
        if (!editor.isVisible) {
          // A returning prompt can reclaim the grid, but a focused text
          // field elsewhere keeps the keyboard even after command completion.
          const attemptId = this.scrollback?.blockManager.runningBlock?.attemptId
          const focus =
            this.keyboardOnGridOrUnclaimed() ||
            (!isTextEntry(document.activeElement) &&
              (!attemptId || this.lifecycle.attempt(attemptId)?.state !== 'open'))
          const sb = this.scrollback
          if (sb) {
            sb.settleAround(() => {
              editor.show({ focus })
              // The scroller just lost the composer's height. Inside the
              // mutation, so the glide measures the settled position once.
              sb.scrollToBottomIfFollowing()
            })
          } else editor.show({ focus })
        }
      }
    } else {
      // The composer leaves the layout entirely, box and all. It used to keep
      // its 77px reserved while a normal-buffer command ran, so the
      // scrollback — which hangs from the scroller's bottom edge — would not
      // jump by that much at every Enter (nocx-i4h04). The settle glide
      // landed in the very next commit and answers the same question better:
      // the displacement is played back as a 140ms transform instead of being
      // designed away. Two answers to one problem, and this was the older
      // one. What it cost was a strip of dead canvas under every running
      // command, which is space an inline TUI on the normal buffer needs —
      // `top` was drawing four rows fewer than the pane could show, while
      // `htop` on the alternate buffer got the whole pane.
      // NOT glided, and it is normally a no-op: a submitted composer leaves
      // the layout at its own departure — inside the submit's settle before
      // ADR-tqjt5rkk, inside the completion's now — and this call only
      // reconciles. Wrapping it cost more than it bought — the running fact
      // arrives in a later task, often while a settle is still animating, and
      // `_glide` cancels in-flight settles before it measures. A no-op
      // mutation would therefore kill a live animation mid-flight and snap the
      // stack, which is the jitter it was meant to remove.
      // THE DEPARTURE OWNS THE BOX WHILE IT WAITS (ADR-tqjt5rkk) — EXCEPT FOR
      // THE ALTERNATE SCREEN. A fact that says "not at a prompt" is what the
      // command publishes after the submit, and it is not a reason to take
      // down a box that already gave up the keys. Two facts do speak: the
      // command's START, which names the attempt this departure is about, and
      // its COMPLETION, whose own length the grace is compared against. The
      // alternate buffer is the third, and it outranks the wait: a full-screen
      // program owns the whole viewport by the shell's own markers, and an
      // inert composer left under `vim` would sit on rows the program is
      // drawing until the grace's deadline took it — so entering it ends the
      // wait and the box leaves NOW, in this same reconciliation.
      if (this._departure !== null) {
        if (this.lifecycle.buffer !== 'alternate') {
          const state = this.lifecycle.state
          if (state.kind === 'running') {
            if (state.attempt.state === 'open') {
              this._departure.attemptId ??= state.attempt.id
            } else if (state.attempt.id === this._departure.attemptId) {
              this._settleDeparture(state.attempt)
            }
          }
          this._updateCapability()
          return
        }
        this._endDeparture()
      }
      this._setEditorPlacement('inline')
      const keyboardWasInEditor = editor.root.contains(document.activeElement)
      // A KEYSTROKE IS NEVER THE PRICE OF A FLICKER (nocx-atpw5.1.41). A
      // non-ready fact with nothing of this pane's running is not a command:
      // it is a state that moved for a reason the person did not cause (a
      // late prompt mark over a submitted attempt did exactly this, and the
      // real start then hid the box for one keystroke). Hiding here hands the
      // keyboard to the pty, so a character the person had already typed
      // lands in the shell instead of their line — measured as `printf`
      // losing its `E` into readline. The line keeps the keyboard until a
      // command this pane can name is actually running.
      // NO RUNNING BLOCK IS CONSULTED, deliberately: a `running` fact opens
      // its card, so `hasRunningCommand()` is already true by the time this
      // runs, and it was true for the spurious interval too. The line is the
      // evidence — a submit empties this composer and gives the keyboard up
      // synchronously (ADR-tqjt5rkk keeps only the PAINT for the grace), so a
      // composer holding text and the keyboard means nobody submitted.
      const typedLineKept = keyboardWasInEditor && editor.getDoc().length > 0
      if (typedLineKept) {
        log.debug('nocx: editor kept at a non-ready fact with no command running', {
          sid: this.session?.sessionId,
          lifecycle: this.lifecycle.state.kind,
          chars: editor.getDoc().length,
        })
        this._updateCapability()
        return
      }
      editor.hide()
      // A delayed start can withdraw the ready composer after submit's
      // handoff already ran. Transfer only its keyboard, never a control's.
      if (keyboardWasInEditor) this.takeKeyboardToGrid()
    }
    // Visibility is the presentation axis; refresh it after the ownership
    // projection has shown or hidden the editor so recovery actions cannot
    // describe the state from before this reconciliation.
    this._updateCapability()
  }

  /** A selection is a quote and a grant whose window follows the selected
   *  rows. Repeating a quote replaces that item's mark so the newest gesture
   *  owns its granularity; the menu remains the explicit whole-block toggle. */
  private grantCurrentSelection(): boolean {
    const selection = window.getSelection()
    if (!selection || selection.isCollapsed) return false
    const grant = grantBlockFromSelection(selection)
    if (!grant || !this.scrollback?.scrollbackInner.contains(grant.blockEl)) return false
    this.ensureGrant(grant)
    return true
  }

  /** WHAT MAKES TWO MARKS THE SAME MARK (nocx-hp8p2.16).
   *
   *  The item id alone does not: every row of one block shares it, so a
   *  second selection in the same output REPLACED the first and a person
   *  could only ever have one line marked. A mark is the item AND the span,
   *  and a whole-block mark is the span-less one. */
  private sameGrant(a: GrantBlock, b: GrantBlock): boolean {
    return a.itemId === b.itemId && a.start === b.start && a.count === b.count
  }

  private ensureGrant(grant: GrantBlock): void {
    const index = this.grantedBlocks.findIndex((item) => this.sameGrant(item, grant))
    this.grantedBlocks =
      index < 0
        ? [...this.grantedBlocks, grant]
        : this.grantedBlocks.map((item, candidateIndex) =>
            candidateIndex === index ? grant : item,
          )
    this.grantController?.setBlocks(this.grantedBlocks)
  }

  private toggleGrant(blockEl: HTMLElement): void {
    const grant = grantBlockFromElement(blockEl)
    if (!grant) return
    // THE MENU IS A TOGGLE FOR THE BLOCK AS A WHOLE. Its label says Mark or
    // Unmark about this block, so with anything of it marked — the block
    // itself, or rows of it (nocx-hp8p2.16) — the action is to clear them
    // all, and with nothing marked it marks the block.
    const marked = this.grantedBlocks.some((item) => item.itemId === grant.itemId)
    const adding = !marked
    const isRunningBlock = this.scrollback?.blockManager.runningBlock?.el === blockEl
    this.grantedBlocks = adding
      ? [...this.grantedBlocks, grant]
      : this.grantedBlocks.filter((item) => item.itemId !== grant.itemId)
    this.grantController?.setBlocks(this.grantedBlocks)
    // The menu's Ask action is the mouse door to the same summon path as
    // Ctrl+Enter. Unmarking remains a pure toggle and never summons.
    if (adding && isRunningBlock) void this.summonEditor(this.canSummonEditor())
  }
  private refreshGrant(blockEl: HTMLElement): void {
    const refreshed = grantBlockFromElement(blockEl)
    if (!refreshed) return
    // EVERY mark on this block, not the first one found: one block can now
    // carry several row marks (nocx-hp8p2.16), and refreshing only one left
    // the rest pointing at the element the freeze replaced.
    if (!this.grantedBlocks.some((grant) => grant.itemId === refreshed.itemId)) return
    this.grantedBlocks = this.grantedBlocks.map((grant) => {
      if (grant.itemId !== refreshed.itemId) return grant
      return grant.start !== undefined && grant.count !== undefined
        ? { ...refreshed, start: grant.start, count: grant.count }
        : refreshed
    })
    this.grantController?.setBlocks(this.grantedBlocks)
  }

  private clearGrants(): void {
    this.grantedBlocks = []
    this.grantController?.setBlocks([])
  }

  dispose(reason?: 'end-session'): void {
    this.sudoCard?.cancel()
    if (this._target) this.hooks.onStepSourceRemoved?.([this._target])
    this._disposed = true
    this._bind.panels.abort()
    this._typedSSHOpening?.abort()
    this._disposeEndsSession = reason === 'end-session'
    this._endOpeningStatement()
    this._cancelDeferredShellSubmissions()
    // A departure timer outliving the pane would fire against a disposed
    // editor.
    this._endDeparture()
    // The input element goes with the pane (nocx-zg3k3.3.1): it holds the
    // keyboard and a live listener set, and a disposed pane that kept either
    // would take keys for a session it no longer has.
    this._intentInput?.destroy()
    this._intentInput = null
    for (const unsubscribe of this._blockRowsUnsubs) unsubscribe()
    this._blockRowsUnsubs = []
    this._blockRowsInFlight.clear()
    this._blockRowsRefreshPending.clear()
    this._blockRowsFinalPending.clear()
    this._restoredRows.clear()
    this._blockIndex.clear()
    this._rowReadOrderObserver?.disconnect()
    this._rowReadOrderObserver = null
    this._rowReadOrderRoot = null
    this._rowReadOrder.clear()
    this._rowReadOrderDirty = true
    this._blockRowsPagePending.clear()
    this._lazyScrollUnsub?.()
    this._lazyScrollUnsub = null
    this._detachLinks?.detach()
    this._detachLinks = null
    this._homeUnsub?.()
    this._scrollerWidthObserver?.disconnect()
    this._scrollerWidthObserver = null
    this._fontMetricObserver?.disconnect()
    this._fontMetricObserver = null
    this._fontUnsub?.()
    this._fontUnsub = null
    if (this._fontRefreshFrame !== 0) cancelAnimationFrame(this._fontRefreshFrame)
    this._fontRefreshFrame = 0
    this._fontRefreshPending = false
    this._themeUnsub?.()
    this._themeUnsub = null
    this._historyRecordedUnsub?.()
    this._historyRecordedUnsub = null
    this._homeUnsub = null
    this.branchSource?.dispose()
    this._mounted = false
    this.mountAbortController?.abort('pane-closed')
    this.mountAbortController = null
    clearTimeout(this._settleTimer)
    this._settleTimer = undefined
    clearTimeout(this.resizeTimer)
    this.resizeTimer = undefined
    // And the prediction's pending frame: a callback landing on a disposed
    // pane would measure nothing that exists (the same rule the paint
    // frame's cancellation below keeps).
    if (this._promptMeasureFrame !== null) {
      cancelAnimationFrame(this._promptMeasureFrame)
      this._promptMeasureFrame = null
    }
    this._lifecycleUnsub?.()
    this._lifecycleUnsub = null
    this._integrationUnsub?.()
    this._integrationUnsub = null
    this._signalUndeliveredUnsub?.()
    this._signalUndeliveredUnsub = null
    this._toolSurfaceUnsub?.()
    this._toolSurfaceUnsub = null
    this._toolSurfaceNoticeDispose?.()
    this._toolSurfaceNoticeDispose = null
    this._publishFailureUnsub?.()
    this._publishFailureUnsub = null
    this._dropPublishNotice()
    this._noticeDispose?.()
    this._noticeDispose = null
    this._dropPaneWaiting()
    this._unreconciledNoticeDispose?.()
    this._unreconciledNoticeDispose = null
    this._lifecycleChangeUnsub?.()
    this._lifecycleChangeUnsub = null
    this._projections?.detach()
    this._titleReconcileUnsub?.()
    this._titleReconcileUnsub = null
    this._ledgerReconciledUnsub?.()
    this._restoreRetryUnsub?.()
    this._restoreRetryUnsub = null
    this._readinessRetryUnsub?.()
    this._readinessRetryUnsub = null
    this._readinessUnsub?.()
    this._readinessUnsub = null
    this._aiConfigUnsub?.()
    this._aiConfigUnsub = null
    this.readiness = null
    this._projections = null
    this.env?.detach()
    this.env = null
    if (this._globalKeydown) {
      document.removeEventListener('keydown', this._globalKeydown)
      this._globalKeydown = null
    }
    if (this._targetChordKeydown) {
      document.removeEventListener('keydown', this._targetChordKeydown, true)
      this._targetChordKeydown = null
    }
    if (this._copyChordKeydown) {
      document.removeEventListener('keydown', this._copyChordKeydown, true)
      this._copyChordKeydown = null
    }
    this._endSummon(true)
    const session = this.session
    if (reason === 'end-session' && session !== null) {
      session.close(() => {
        showToast({
          level: 'danger',
          key: `session-lifecycle:${session.sessionId}`,
          message: t('session.close.failed', 'Could not end the session — it may still be running'),
        })
      })
    } else session?.detach()
    this._parkedLocal?.handle.forgetParkedPane()
    this._parkedLocal = null
    // The pane stops answering the seam with its death: a dead pane's
    // reader has no model worth reading and no session to be found under.
    if (this._boundSessionId !== null) {
      paneScreenReaders.delete(this._boundSessionId)
      paneScreenMappings.delete(this._boundSessionId)
    }
    this._cellModel = null
    this._releaseHiddenFrames()
    this._acceptFrame = null
    this._selectionGesture?.dispose()
    this._selectionGesture = null
    this._connectionMark?.dispose()
    this._connectionMark = null
    this._connectionHead?.dispose()
    this._connectionHead = null
    this._inventoryOffer?.dispose()
    this._inventoryOffer = null
    this._paneErrorCard?.dispose()
    this._paneErrorCard = null
    this._connectionUnsub()
    this._connectionStore.dispose()
    this._openedUnsub()
    // The painter dies before the input layer that sits above it: the
    // batch's pending frame is cancelled (a callback landing on a disposed
    // pane is a leak, not a paint), the fit's probe and font listener leave
    // the DOM and the document, and the surface goes with the pane.
    if (this._paintFrameHandle !== 0) {
      cancelAnimationFrame(this._paintFrameHandle)
      this._paintFrameHandle = 0
    }
    this._pendingPaint = null
    this._painter?.dispose()
    this._painter = null
    this._painterSurface?.remove()
    this._painterSurface = null
    this._cellFit?.dispose()
    this._cellFit = null
    this._liveHistory?.dispose()
    this._liveHistory = null
    this._pasteMenuDispose?.()
    this._pasteMenuDispose = null
    this.editor?.dispose()
    this.recall?.destroy()
    this.recall = null
    this.scrollback?.dispose()
    this.paneContext?.remove()
    this.paneContext = null
    this.destroyReceipt()
    this.clearGrants()
    this.grantController?.destroy()
    this.grantController = null
    this.markAffordance?.dispose()
    this.markAffordance = null
    document.removeEventListener('selectionchange', this.onSelectionChange)
    document.removeEventListener('pointerdown', this.onSelectionPointerDown, true)
    document.removeEventListener('pointerup', this.onSelectionPointerUp, true)
    document.removeEventListener('pointercancel', this.onSelectionPointerUp, true)
    document.removeEventListener('mouseup', this.onSelectionMouseUp)
    this.indicator = null
    this.promptVault?.destroy()
    this.promptVault = null
    this.completion?.destroy()
    this.completion = null
    this.ledger = null
    // The pane stops being a drop target the moment its session is gone: a
    // stale data-session-id would route a drop to a tab that no longer
    // exists, and the ticket minted for it would sit out its TTL for
    // nobody.
    this.clearFileDropTarget()
    this._dropDetach?.()
    this._dropDetach = null
    // The binding a drop opened dies with the pane. Nothing else holds it —
    // the Files panel opens its own — so leaving it would leak a provider
    // and a pooled SSH reference for the life of the session.
    if (this._uploadBinding !== null) {
      const binding = this._uploadBinding
      this._uploadBinding = null
      void createFilesPanelServices(this.client.dispatcher)
        .close(binding)
        .catch(() => {})
    }
    this.host = null
  }

  /**
   * Wire the drop gesture onto this pane (design §4, §5.5).
   *
   * Everything about WHAT a drop means lives in files/terminal-drop.ts —
   * including D9, that whoever has the dropped file's path inserts it and
   * whoever has only its bytes uploads them, so a desktop drop on a local
   * tab inserts and starts no transfer while a browser drop on the same tab
   * uploads into its cwd. What lives here is the three things only the pane
   * can answer: which machine it is on, where text goes when it is typed
   * at, and which binding a write is addressed by.
   *
   * The upload surface is resolved from the dispatcher this pane already
   * holds, which is how the terminal and the Files panel end up sharing ONE
   * transfer store: two would each mint a row for every transfer the other
   * started.
   */
  private attachDrop(target: HTMLElement): void {
    const surface = uploadSurfaceFor(this.client.dispatcher)
    this._dropDetach = attachTerminalDrop({
      element: target,
      // Read at drop time and never captured: the tab's cwd moves under it,
      // and the answer is null inside a hand-typed ssh — where this tab
      // cannot speak for the machine in front of it, and an upload
      // addressed by the local session would put the file on the wrong
      // one (§0).
      origin: () => {
        const o = this.activeOrigin()
        if (o === null) return null
        return {
          sessionId: o.sessionId,
          kind: o.kind,
          cwd: o.cwd,
          cwdVerified: o.cwdVerified,
          // Which machine the file lands on, recorded when the transfer
          // starts because the operations list has no tab to ask later.
          machine: o.machine ?? '',
          // The axis, so a drop on a tab the helper does not serve answers
          // with the same sentence the head draws and sends nothing
          // (design §5.10, C25/C26).
          connection: o.connection,
        }
      },
      services: surface.services,
      flow: surface.flow,
      bindingFor: (sessionId) => this.uploadBinding(sessionId),
      // The ONE existing owner of "put text where the person is typing":
      // the draft at a prompt, the pty at a password prompt. A drop does
      // not decide which.
      insert: (text) => {
        void this.insertSnippet(text)
      },
      report: (message, level) => showToast({ message, level }),
    })
  }

  /** The pane's files binding, opened once and reused. Concurrent drops
   *  share the one in-flight open rather than racing two bindings into
   *  existence, of which one would then be leaked. */
  private uploadBinding(sessionId: string): Promise<string | null> {
    if (this._uploadBinding !== null) return Promise.resolve(this._uploadBinding)
    if (this._uploadBindingInFlight !== null) return this._uploadBindingInFlight
    const services = createFilesPanelServices(this.client.dispatcher)
    this._uploadBindingInFlight = services
      .open(sessionId)
      .then((res) => {
        // Disposed while the open was in flight: close what we asked for
        // rather than holding a binding for a pane that is gone.
        if (this._disposed) {
          void services.close(res.bindingId).catch(() => {})
          return null
        }
        this._uploadBinding = res.bindingId
        return res.bindingId
      })
      .catch((err: unknown) => {
        log.warn('nocx: the files binding for an upload could not be opened', {
          error: err instanceof Error ? err.message : String(err),
        })
        return null
      })
      .finally(() => {
        this._uploadBindingInFlight = null
      })
    return this._uploadBindingInFlight
  }

  /** Mark the pane element as the native file-drop target for this session
   *  (see the call site in mount for why both attributes are needed). */
  private markAsFileDropTarget(sessionId: string): void {
    const pane = this._paneTarget
    if (!pane) return
    pane.setAttribute('data-file-drop-target', TERMINAL_DROP_TARGET)
    pane.setAttribute('data-session-id', sessionId)
  }

  /** Stop being a drop target — the session behind it is gone. */
  private clearFileDropTarget(): void {
    const pane = this._paneTarget
    if (!pane) return
    pane.removeAttribute('data-file-drop-target')
    pane.removeAttribute('data-session-id')
  }

  /** The person's shell submit, from the composer or from a line the startup
   *  composer took while the shell was still proving itself (nocx-evj4b.1.6).
   *  ONE owner for both: a released line must arrive exactly as a pressed
   *  Enter's line does — the ledger record, the keyboard handoff, the
   *  running block and the byte route are the submit's, not the surface's.
   */
  /** HOW A COMPOSER SUBMIT IS FRAMED (owner, 2026-11-10; nocx-evj4b.1.2).
   *
   *  With shell integration active — the pane's command blocks are the
   *  transcript — and the shell at its prompt, a submit is NEVER bracketed:
   *  the editor holds the whole line, so the markers protect nothing, and over
   *  ssh a mode belief the terminal cannot prove (the far side's own
   *  `ESC[?2004h` can be consumed before the parser sees it) made one
   *  session's framing alternate — a far shell without bracketed paste ran
   *  `\x1b[200~echo …` as text.
   *
   *  With no integration, and whenever a program is running inside a block (a
   *  REPL, `read`, any foreground program), the composer's text goes to THAT
   *  program, and its own announcement is the answer: the runtime frames by
   *  the mode the program set at encode time.
   */
  private submitPasteFraming(): 'auto' | 'bare' {
    if (this.hasRunningCommand()) return 'auto'
    return this.lifecycle.state.kind === 'prompt_ready' ? 'bare' : 'auto'
  }

  private submitFromComposer(
    doc: string,
    plan?: SubmitPlan,
    /** The target this line was TYPED for. A released held line carries the
     *  one it was held by, never whatever target is active at release
     *  (sequence 3); a pressed Enter leaves this out and the registry answers. */
    typedFor?: InputTarget,
    /** Called exactly once when this submission has RESOLVED — its bytes
     *  written, or its write withdrawn. The held queue waits on it so the
     *  next line cannot overtake this one (sequence 2). */
    onDelivered?: () => void,
    /** The bind this line was typed for. A pressed Enter leaves it out and it
     *  is taken NOW, which is the same instant; a released held line passes
     *  the one its entry recorded (review round 6). */
    origin: BindIdentity = this._currentBind(),
  ): void {
    // Routing, ADR-0004 §3: the registry decides where the document
    // goes. A QUESTION is not a command — the shell orchestration
    // below (keyboard handoff, ledger record, running block,
    // lifecycle attempt) belongs to the shell target only. The
    // agent target owns its whole flow (frame mint, ask, answer
    // block), so the handoff never runs for it: the grid keeps its
    // keys, the flow gains no phantom running block, and no
    // attempt is opened for prose (nocx-x8s2.2).
    const active = typedFor ?? this.inputTargets!.active()
    // The per-target corpus (nocx-4ff.7): every submission is
    // recorded under the ACTIVE target's id, so the shell's
    // commands and the agent's questions never interleave. The
    // shell's recall reads the store, not this; the agent's (and
    // any future target's) recall serves from it. The id is the
    // registry's own — the same seam that routed the submit.
    this.targetState.record(active.id, {
      doc,
      cwd: this._cwd,
      host: this._host,
      at: Date.now(),
    })
    // THE FRAMING IS THE GESTURE'S ANSWER (owner, 2026-11-10; nocx-evj4b.1.2):
    // a submit is written after the attempt round trip, and by then the program
    // it starts may already be running — asking the pane then would read the
    // new program's state and, with integration live, lose the bare submit the
    // prompt deserved.
    const framing = this.submitPasteFraming()
    if (!active.routesToShell) {
      // The target surfaces its own refusal (onRefusal → the
      // toast); the rethrow is for programmatic callers, so the
      // fire-and-forget path swallows it.
      // The target takes the marks its own submission carried (a question)
      // and leaves them when it carried none (a message into the running
      // turn), so this path never clears a choice the submit did not use.
      void active
        .submit(doc, { targetId: active.id })
        .catch(() => {})
        .finally(() => onDelivered?.())
      return
    }
    if (this._typedSSHPlainAction !== null) this._dismissTypedSSHHead()
    const submit = (notifyDelivered = true): void => {
      // The atomic handoff transfers input ownership to the grid at
      // the moment the editor gives it up — not when the running fact
      // lands (an RPC round trip later). The editor already released the
      // keys in commit; a grid that is not yet the keyboard's owner
      // drops keys typed into the gap, so a program waiting on stdin
      // (read, ssh, less) starves with no editor and no input surface
      // (nocx-u7uh.23, nocx-yb5y).
      // _syncLifecycleOwnership reconciles this on every fact.
      //
      // THE BOX KEEPS ITS PLACE UNTIL THE COMMAND'S OWN LENGTH SAYS
      // OTHERWISE (ADR-tqjt5rkk). Armed HERE, on the person's own shell
      // submit and nowhere else: this is the only call that took the
      // composer off the screen, and the only one that has a composer to
      // take down. The bound covers a command that never reports its
      // completion at all — no attempt, or no prompt — so the box cannot
      // wait forever on a fact that is not coming.
      this._armDeparture('measuring', SUBMIT_GRACE_MS)
      //
      // Both lines, always in this order and never one without the
      // other: the keyboard changes hands HERE, and from here until
      // the command's own bytes have gone out the grid's bytes queue
      // behind them (holdRawUntilSubmitted). Handing the keyboard over
      // without the queue is what turned a dropped keystroke into a
      // reordered one — measured, the letters of the next input
      // arriving at the pty ahead of the command that was going to
      // read them.
      // The ONE shell submit orchestration (submitShellCommand):
      // the keyboard handoff (a person's submit takes the grid; the
      // agent's never does — ADR-0020 decision 1), the ledger record
      // and the lifecycle attempt all run in one place, and this call
      // differs from the agent's by exactly the author, the handoff
      // and the byte route (nocx-tjppv). Neither opens a card: the
      // block is the projection of the runtime's authenticated start
      // (nocx-2v80t.3.2).
      this.submitShellCommand({
        doc,
        recordLine: plan?.recordLine ?? doc,
        author: active.author,
        takeKeys: true,
        framing,
        sendLine: (d) => void active.submit(d, { targetId: active.id, framing }),
        onDelivered: notifyDelivered ? onDelivered : undefined,
        origin,
      })
    }
    const local =
      !this.sshOpts &&
      !this._parkedLocal &&
      !this._typedSSH &&
      !this.hasRunningCommand() &&
      this.lifecycle.domainStack.length <= 1
    const typed =
      local && (plan === undefined || plan.recordLine === doc) ? typedSSHPlan(doc) : null
    if (typed && this._bindIsCurrent(origin)) {
      if (
        this.lifecycle.state.kind === 'prompt_ready' &&
        !this.nativeMode &&
        this.session?.paneRef() &&
        this._paneTarget
      ) {
        void this._submitTypedSSH(typed, origin, submit, onDelivered)
        return
      }
      this._showPlainTypedSSH(
        t(
          'connection.plain.localIntegrationRequired',
          'The local shell has no command integration',
        ),
      )
    }
    submit()
  }

  private _showPlainTypedSSH(reason: string): void {
    showToast({
      level: 'info',
      message: t('connection.typedPlain', 'Running with OpenSSH: {reason}', { reason }),
    })
  }

  private _dismissTypedSSHHead(): void {
    this._typedSSHPlainAction = null
    this._typedSSHPlainPressed = false
    this._connectionHead?.dispose()
    this._connectionHead = null
    this._connectionStore.beginOpen()
  }

  private async _submitTypedSSH(
    typed: TypedSSHPlan,
    origin: BindIdentity,
    submit: (notifyDelivered?: boolean) => void,
    onDelivered?: () => void,
  ): Promise<void> {
    const target = this._paneTarget
    if (!target || this._typedSSHOpening !== null) {
      onDelivered?.()
      return
    }
    this._dismissTypedSSHHead()
    this._mountConnectionHead(target, `ssh ${typed.host}`)
    this.takeKeyboardToGrid()
    const held = this.holdRawUntilSubmitted()
    const opening = new AbortController()
    this._typedSSHOpening = opening
    let runPlain = false
    let bound = false
    try {
      const registered = await this.pane.registered
      if (opening.signal.aborted || !this._bindIsCurrent(origin)) return
      if (registered) {
        bound = await this.openHostedOverLocal(
          (size, anchor) =>
            this.openSessionWithHostKeyRecovery(opening.signal, () =>
              this._connectionClient.openTyped(size, typed, anchor, opening.signal),
            ),
          typed,
        )
        if (bound && opening.signal.aborted && this.session && this._parkedLocal) {
          const remote = this.session
          try {
            await remote.cancelParkedOpen()
            if (this.session !== null) await this._restoreIfLocalIsActive(this.session)
          } catch (err) {
            if (this._parkedLocal && !(await this._restoreIfLocalIsActive(remote))) {
              showToast({ level: 'danger', message: String(err) })
            }
          }
        }
      } else {
        this._showPlainTypedSSH(
          t('connection.plain.noPaneBinding', 'This pane cannot park its local shell'),
        )
        runPlain = true
      }
    } catch (err) {
      if (!opening.signal.aborted && this._bindIsCurrent(origin)) {
        const data =
          err instanceof RpcError && err.code === -32015
            ? (err.data as Partial<OpenTypedPlain['data']> | null)
            : null
        if (data?.reason) {
          this._showPlainTypedSSH(plainReason(data.reason))
          runPlain = true
        } else {
          this._discardConnectionTypeAhead()
          if (this._connectionStore.plainOffer() !== null) {
            this._typedSSHPlainAction = () => {
              this._dismissTypedSSHHead()
              if (this._bindIsCurrent(origin)) submit(false)
            }
          }
          showToast({
            level: 'danger',
            message: t('connection.typedOpenFailed', 'Could not open SSH: {error}', {
              error: err instanceof Error ? err.message : String(err),
            }),
          })
        }
      }
    } finally {
      this._typedSSHOpening = null
      if (!bound && this._typedSSH === null && this._typedSSHPlainAction === null) {
        this._dismissTypedSSHHead()
      }
      if (!runPlain) {
        if (this._heldRaw === held) this.takeHeldWindow()
        if (bound && !held.cancelled && this._parkedLocal !== null) {
          this._heldTypeAhead = held.keys.concat(this._heldTypeAhead)
          this._applyTypeAhead(this._connectionCondition)
        }
        if (!bound && this._bindIsCurrent(origin)) this._syncLifecycleOwnership()
        onDelivered?.()
      }
    }
    if (runPlain) submit()
    else if (this._typedSSHPlainPressed) {
      // A press that beat the refusal still runs the same one-shot action.
      this._typedSSHPlainAction?.()
    }
  }

  // ── the shell submit orchestration (nocx-tjppv) ────────────────────────

  /** The ONE path a command takes to the pty (ADR-0004 §2's atomic handoff,
   *  ADR-0024 §5's app-owned attempt). A human command and an agent-run
   *  command differ by exactly three things: the author minted at submit
   *  (design §3.1), whether the keyboard changes hands (a person's submit
   *  takes the grid; the agent's never does — ADR-0020 decision 1: the
   *  agent never takes the user's keys), and how the bytes are sent (the
   *  active shell target vs the lane's own paste+CR). Everything else —
   *  the ledger record, the lifecycle attempt, the fail-open write — is one
   *  implementation, never two.
   *
   *  The submission opens NO card (nocx-2v80t.3.2): the block is the
   *  projection of the runtime's authenticated start, not of the client's
   *  guess at submit time. It opens only the ledger record and writes the
   *  bytes; _openAuthenticatedBlock opens the card when the fact arrives.
   *
   *  Returns the ledger record id and the submit token minted here — the
   *  agent-run wait parks under the token and transfers to the block at
   *  the authenticated start. */
  private submitShellCommand(opts: {
    doc: string
    recordLine: string
    author: CommandAuthor
    takeKeys: boolean
    /** The framing taken at the gesture (nocx-evj4b.1.2); absent lets the
     *  target's own provider answer. */
    framing?: 'auto' | 'bare'
    sendLine: (d: string) => void
    /** The broker request that caused this assistant submission. */
    requestId?: string
    /** The broker withdraws this request while the attempt-open round trip
     *  is in flight. The write gate is checked after that round trip and
     *  immediately before the bytes are handed to the renderer. */
    beforeWrite?: () => boolean
    /** ADMISSION, FOR THE AGENT LANE ONLY (ALX-2836). A person's Enter is
     *  fail-open on purpose — a control plane that is busy must not swallow
     *  what they typed — but an assistant's command is a decision that can be
     *  refused and told why: the shell must be at a ready prompt AND the
     *  lifecycle must accept the attempt, or NOT ONE BYTE goes out. */
    admission?: AgentSubmitAdmission
    /** Fired exactly once, when the submission has RESOLVED: the bytes are on
     *  the pane's intent queue, or the write was withdrawn. Every path that
     *  ends without writing fires it too — the held queue's next line waits on
     *  it, and a withdrawal must not stall the chain (sequence 2). */
    onDelivered?: () => void
    /** The bind this command was typed for (review round 6). Every step below
     *  — the ledger record, the attempt RPC, the write — is judged against it
     *  and not against the session bound when the step happens to run. Absent
     *  means the caller submitted synchronously, so now IS the moment. */
    origin?: BindIdentity
  }): { ledgerId: number | null; submitId: string | null } {
    if (!this._hasUsableSession) {
      throw new Error('This pane has no usable session; the command was not sent.')
    }
    const { doc, recordLine, author, takeKeys, sendLine, beforeWrite } = opts
    // THE SESSION THIS COMMAND BELONGS TO (review rounds 4 and 6): the bind
    // captured at the Enter, never the one bound when a step happens to run.
    // The write happens after the attempt round trip, and the byte route reads
    // THIS.session when it finally runs — so a session lost and replaced inside
    // that window would receive a command typed for its predecessor.
    const origin = opts.origin ?? this._currentBind()
    // THE BIND THIS SUBMISSION STARTED ON (review round 10): every callback
    // below — the attempt's settlement, the ledger binding, the write — acts
    // on THIS object or does nothing at all. The origin names the same bind on
    // the wire; this is the object itself.
    const bind = this._bind
    // ONE delivery fact per submission, however many paths can end it.
    let delivered = false
    const settle = (): void => {
      if (delivered) return
      delivered = true
      opts.onDelivered?.()
    }
    // THE BIND MOVED BEFORE ANY STEP OF THIS COMMAND COULD RUN (review round
    // 6). Nothing below belongs to the session that is bound now — not the
    // prompt prediction, not the keyboard handoff, not the ledger record, not
    // the attempt — so none of it runs. Settled, so a waiting held queue moves
    // on rather than stalling behind a command that will never go out.
    if (!this._bindIsCurrent(origin)) {
      log.warn('nocx: a submitted command was dropped — its session is gone', {
        pane: this.pane.paneId,
        heldGeneration: origin.generation,
        generation: this._bindGeneration,
      })
      settle()
      return { ledgerId: null, submitId: null }
    }
    // The pending prompt prediction flushes HERE (nocx-2v80t.3.55): the
    // last moment that is both synchronous with the person's Enter and
    // before any byte of this command can move. The handoff has already
    // emptied the editor, so the measure runs against `doc` — the line
    // being submitted — not against whatever the composer holds now.
    this._flushPromptPrediction(doc)
    // The window this submission ARMS — null for the agent lane, whose bytes
    // never hold the grid's queue (takeKeys). Held by reference, not
    // re-read from the field later: see holdRawUntilSubmitted.
    let heldWindow: HeldWindow | null = null
    if (takeKeys) {
      this.takeKeyboardToGrid()
      heldWindow = this.holdRawUntilSubmitted()
    }
    // Where the command RUNS, captured before anything below can change it.
    // Entering an environment blanks `_cwd` (we know the host, not the
    // remote directory), and the ledger and the block both read it further
    // down — so `ssh pi@…` was recorded with no directory and vanished from
    // a history scoped to "this directory". The command ran here, whatever
    // it goes on to do.
    const submitCwd = this._cwd
    // An empty line is a bare newline: no execution, no attempt, no ledger
    // record (CommandLedger.open refuses empty commands) and no block. The
    // shell still gets its newline — a conventional terminal stays
    // conventional.
    /** The command's own bytes, and the held window's keys after them. */
    let executionLine = doc
    const deliverCommand = (taken: HeldWindow | null): void => {
      try {
        // A Ctrl-C that arrived while this submission was in flight
        // (nocx-xn63t.6.12): the line is not to run. Nor is it "run and then
        // interrupt" — the interrupt came first, and writing the command
        // would put it at the pty with the shell's line editor already told
        // to discard the line. So the command is not written AT ALL, and
        // there is nothing at the pty for an 0x03 to mean: no interrupt is
        // written for it either.
        //
        // Read from the window THIS submission armed. Taking the queue tells
        // us what the pane last held, which after another submission has
        // taken it is not this window — and reading the cancellation from
        // there would resurrect exactly the line the person withdrew.
        if (heldWindow?.cancelled === true) {
          // No card to withdraw (nocx-2v80t.3.2): the submit opened none,
          // and the bytes below were never written. The ledger record stays
          // unbound and running, persisting nothing — the same residue the
          // agent lane's withdrawal leaves.
          return
        }
        submitCommand(executionLine, {
          // The deferred half of the handoff to the grid: the synchronous call
          // above already took the keyboard at commit, and this one only
          // repairs it if the round trip left it on nobody
          // (takeKeyboardToGridAfterSubmit).
          focusGrid: () => this.takeKeyboardToGridAfterSubmit(),
          sendDoc: sendLine,
        })
        // The command is on the pane's intent queue, ahead of any key that
        // follows it, and the running fact has not been applied yet. That is
        // not the held window and not the running command: it is the
        // interval an unclaimed keyboard must still be read in
        // (nocx-atpw5.1.20).
        if (takeKeys) this._submittedAwaitingStart = true
      } finally {
        // In a `finally`, and fail-open: a write that threw sent nothing,
        // and holding the keys anyway would swallow them for the rest of the
        // session. Late at a prompt is a line the user can see and erase;
        // silently gone is not.
        //
        // A cancelled window holds no keys — the interrupt discarded them —
        // so this is empty on the withdrawal path by construction, never by
        // a second rule about which keys a cancelled submission may carry.
        for (const intent of taken?.keys ?? []) this.sendIntent(intent)
      }
    }
    const write = (): void => {
      let deferred = false
      try {
        // A COMMAND HELD FOR A SESSION THAT IS GONE IS DROPPED, never delivered
        // elsewhere (review rounds 4 and 6). Checked at the write itself,
        // because the round trip above is exactly the window a loss and
        // reconnect fit in; the held queue checks it again at release, so a
        // line that outlived its session is not even opened against the new
        // one.
        if (this._bind !== bind || !this._bindIsCurrent(origin)) {
          log.warn('nocx: a submitted command was dropped — its session is gone', {
            pane: this.pane.paneId,
            heldGeneration: origin.generation,
            generation: this._bindGeneration,
          })
          return
        }
        // THE GRID THE COMMAND RUNS AT IS APPLIED BEFORE ITS BYTES GO OUT
        // (nocx-evj4b.1.9). The prompt prediction measures that height at the
        // Enter, but its report rides the settle timer while the attempt's own
        // round trip is already in flight. On a slow machine the bytes reached
        // a pty that was still the prompt's taller grid: the program drew for
        // the taller screen, and the resize that followed scrolled its first
        // rows into the block's body — the owner's `top` losing its summary.
        // Waiting for the receipt here costs one round trip already applied
        // (the receipt is shared with the debounced report, not re-sent).
        deferred = true
        const deliver = (): void => {
          try {
            if (this._bind !== bind || !this._bindIsCurrent(origin)) return
            // The broker can withdraw during either the attempt or geometry
            // round trip. The sender marks its queue hand-off synchronously,
            // just before the first intent.
            if (beforeWrite && !beforeWrite()) return
            // Keep raw input held through the geometry receipt, then detach
            // immediately before paste/Enter and replay it after the command.
            deliverCommand(this.takeHeldWindow())
          } finally {
            // Written, or withdrawn — either way this submission has RESOLVED,
            // and whoever is waiting for its delivery may go on.
            settle()
          }
        }
        void this.awaitSubmitGeometry().then(deliver, deliver)
      } finally {
        if (!deferred) {
          // The early returns above wrote nothing: this submission has
          // RESOLVED too, and whoever is waiting on it may go on.
          settle()
        }
      }
    }
    if (recordLine === '') {
      write()
      return { ledgerId: null, submitId: null }
    }
    const st = this.lifecycle.state
    // ADMISSION IS DECIDED BEFORE ANYTHING NAMES THIS COMMAND (review finding
    // 3 of 66de4d10a). The record used to be opened and the tab's title
    // recomposed before the lane was asked whether it could take a command at
    // all — so a refused agent command stayed the tab's "running" command
    // (`runningCommandTitle` reads the latest running record) and a later
    // shell-originated start could bind itself to it, putting the person's
    // command in history under the agent's text and author. Nothing exists to
    // withdraw if nothing was opened: this return is the whole refusal.
    if (opts.admission !== undefined) {
      const reason = agentLaneRefusal(st)
      if (reason !== null) {
        log.warn('nocx: an agent command was refused before any byte was written', {
          pane: this.pane.paneId,
          reason,
        })
        settle()
        opts.admission.refused(reason)
        return { ledgerId: null, submitId: null }
      }
    }
    // SEVERED (ADR-0024): the ssh attempt binding (expected passport id,
    // tagged A→B entry, local-D completion) and the environment-entry
    // heuristic (docker, su, …) are deleted with the marker cycle — nothing
    // stream-derived may activate an environment, and without a completion
    // there is nothing to restore. The submitted line still opens a ledger
    // record (the app-owned ordering ADR-0024 §5 keeps); the card waits for
    // the runtime's authenticated start (nocx-2v80t.3.2).
    let ledgerId: number | null = null
    // The correlation token this submit minted, carried on the record it just
    // opened and sent with the attempt request below, so the published
    // attempt names the record instead of the projection guessing which one
    // it belongs to (nocx-td6d4.10).
    let submitId: string | null = null
    const submittingLedger = this.ledger
    if (submittingLedger) {
      const rec = submittingLedger.open(recordLine, submitCwd, this._host, author)
      ledgerId = rec.id
      submitId = rec.submitId
    }
    // The submitted line is now the running command: recompose the title
    // immediately (nocx-n8n82 — a pane is named by what runs in it). The
    // running fact arrives later over the wire, and a conventional shell
    // may never send one.
    this.pushTitle()
    // NO CLEAR DECIDED HERE EITHER (nocx-2v80t.3.17): the client no longer
    // guesses a clear from the command's text at submit time — the backend
    // parses the real VT erase and tells attached clients over block.cleared
    // (subscribed below, beside block.grew/block.closed).
    // NO CARD OPENS HERE (nocx-2v80t.3.2). The submit is the client's
    // guess that a command is about to run; the card's boundaries are what
    // the backend sent. The published running fact (which the backend
    // emits BEFORE the RPC response, inside SubmitAttempt) opens the block
    // through the projections' bindBlock, one row below the cursor line
    // for the shell's echo (nocx-4yhi) — the geometry rule the old
    // submit-time open carried, now cut on the runtime's word.
    // THE ATTEMPT IS A DECLARATION, NOT A HOPE (ALX-2836). One closure builds
    // its params and one opens it, so the person's Enter and the agent's
    // command declare exactly the same thing — the attempt's identity, the
    // ledger author and the correlation token are written once — and the only
    // difference between them is what a REFUSAL means (see openAttempt's two
    // outcomes below).
    const attemptParams: LifecycleSubmitAttemptParams | null =
      st.kind === 'prompt_ready'
        ? {
            domain: st.domain.id,
            command: recordLine,
            cwd: submitCwd,
            host: this._host,
            // The submitting target's own author, in the ledger's words — the
            // same mapping history-client.ts makes, because both calls write
            // one column (design §3.1, nocx-iadtt).
            source: author === 'agent' ? 'assistant' : 'user',
            ...(submitId ? { submitId } : {}),
            ...(opts.requestId ? { requestId: opts.requestId } : {}),
          }
        : null
    const openAttempt = (): Promise<LifecycleSubmitAttempt> => {
      if (attemptParams === null) {
        return Promise.reject(new Error('the shell is not at a ready prompt'))
      }
      return new LifecycleClient(this.client.dispatcher).submitAttempt(attemptParams)
    }
    /** Refuse an AGENT submission before any byte was written, and WITHDRAW
     *  the record it had already opened: the command never reached the pty,
     *  so no attempt will ever carry its status and no later start belongs to
     *  it. `orphan` is the wrong word here — it says the next unattributed
     *  attempt IS this command, which is true only where the bytes went out
     *  (review finding 3 of 66de4d10a). The title is recomposed because
     *  `runningCommandTitle` reads the latest running record, and a refused
     *  command was named by the tab until this ran. A person's path never
     *  reaches here — its fail-open contract is deliberate and is stated at
     *  each early return. */
    const refuseSubmission = (reason: string, definitive = true): void => {
      if (ledgerId !== null && this.ledger?.withdraw(ledgerId) !== null) {
        this.pushTitle()
      }
      log.warn('nocx: an agent command was refused before any byte was written', {
        pane: this.pane.paneId,
        ledgerId,
        reason,
      })
      settle()
      opts.admission?.refused(reason, definitive)
    }
    const retainUnconfirmedSubmission = (): void => {
      // The server may already own the attempt and its launcher. Retain
      // the reference-intact draft and leave the PTY alone.
      if (ledgerId !== null) submittingLedger?.withdraw(ledgerId)
      if (this._bind === bind && this._bindIsCurrent(origin)) {
        this.pushTitle()
        if (heldWindow !== null && this._heldRaw === heldWindow) {
          this.takeHeldWindow()
          this._endDeparture()
          const target = this._shellTargetId()
          const draft =
            this.activeTargetId === target
              ? this.editor?.getDoc()
              : (this.targetState.draft(target)?.text ?? '')
          if (!heldWindow.cancelled && draft === '') this._restoreShellDraft([recordLine])
        }
        if (!heldWindow?.cancelled) {
          showToast({
            level: 'warning',
            message: t('terminal.submit.unconfirmed', 'Command submission could not be confirmed.'),
          })
        }
      }
      settle()
    }
    if (st.kind !== 'prompt_ready') {
      // No live domain: nothing to attach the app-owned text to. The
      // shell's own start (if any) opens a shell-originated attempt and
      // its block through the same projection — a conventional terminal
      // stays conventional, and the privacy rule holds either way.
      //
      // NOT orphaned, deliberately, though no attempt will echo its token
      // here either. Orphaning invites the next unattributed attempt to
      // claim the record, and that is only sound when the next one really is
      // this command — which holds on the refusal path below, where the
      // bytes go out at a LIVE prompt and the shell's start follows them. A
      // lane with no domain has no integration to produce a start at all, so
      // the attempt that eventually arrives may belong to a different
      // command entirely, and binding it here would store one command's exit
      // status under another's text — the defect nocx-td6d4.10 removed.
      write()
      return { ledgerId, submitId }
    }
    // ADR-0024 decision 5: the app-owned attempt opens BEFORE the bytes that
    // can cause the shell's own start are written to the pty; the later
    // authenticated start attaches to it and replaces nothing. Its round trip
    // deliberately overlaps the geometry wait below — serialising the two
    // would put a second round trip in front of every command's bytes.
    //
    // WHO PAYS FOR A REFUSED ATTEMPT DIFFERS BY CALLER. A person's Enter stays
    // fail-open (the bytes go out and the command is merely unattributed): a
    // busy control plane must not swallow what they typed. An AGENT's command
    // is an answer to the model, so a refusal is answered — no bytes at all —
    // and the run says why (ALX-2836).
    void openAttempt().then(
      (attempt) => {
        if (attempt.invocation === 'protected' && !attempt.sudoLaunchLine) {
          void new LifecycleClient(this.client.dispatcher)
            .abandonAttempt(attempt.id)
            .catch(() => {})
          if (opts.admission) refuseSubmission('run: the protected launcher was unavailable')
          else retainUnconfirmedSubmission()
          return
        }
        if (opts.admission && !opts.admission.accepted(attempt.id)) {
          settle()
          return
        }
        // The attempt belongs to the bind this command was typed for (review
        // round 6). A session replaced during the round trip must not have
        // its new attempt bound to the old session's ledger record; the
        // write below is fenced separately, so the bytes stay put either way.
        if (ledgerId !== null && this._bind === bind && this._bindIsCurrent(origin)) {
          this.bindHistoryAttempt(attempt.id, ledgerId)
        }
        executionLine = attempt.sudoLaunchLine ?? doc
        write()
      },
      (err: unknown) => {
        const protectedRefusal = err instanceof RpcError && err.code === -32017
        if (opts.admission) {
          refuseSubmission(
            'run: the shell did not accept this command — ' +
              (err instanceof Error ? err.message : String(err)),
            protectedRefusal || (err instanceof RpcError && err.code === -32602),
          )
          return
        }
        if (
          protectedRefusal ||
          isOutcomeUnknownAnswer(err) ||
          (err instanceof TransportUnavailableError && err.delivery === 'unknown')
        ) {
          retainUnconfirmedSubmission()
          return
        }
        // STILL fail-open — the bytes go out either way, and swallowing a
        // command because the control plane was busy is the worse failure.
        // What changes is that it stops being invisible: this rejection and
        // a success took the same silent path, so a refused submit and a
        // healthy one were indistinguishable from every surface, while the
        // record left behind could never be bound by token.
        if (ledgerId !== null) this.ledger?.orphan(ledgerId)
        log.warn('nocx: the lifecycle attempt was refused; the command runs unattributed', {
          pane: this.pane.paneId,
          ledgerId,
          error: err instanceof Error ? err.message : String(err),
        })
        write()
      },
    )
    return { ledgerId, submitId }
  }

  /** Open the running block an authenticated start names (nocx-2v80t.3.2).
   *  Both origins arrive here: the shell's own start event and the published
   *  app-owned attempt. The block is the projection of the fact — its text
   *  comes from the attempt, its author from the ledger record the submit
   *  opened, its row from the accepted backend cursor at fact time — never a
   *  renderer estimate made before the runtime had spoken. An agent lane's parked run
   *  wait transfers to the block here, keyed by the submit token the
   *  attempt echoes. */
  showSudoPassword: SudoPasswordTarget['showSudoPassword'] = (prompt, send) => {
    this.sudoCard?.cancel()
    let unmount: (() => void) | undefined
    const close = () => {
      unmount?.()
      unmount = undefined
      if (this.sudoCard === card) this.sudoCard = undefined
    }
    const card = {
      attemptId: prompt.attemptId,
      mount: (host: HTMLElement) => {
        unmount ??= mountSudoPasswordCard(host, prompt, send)
      },
      cancel: () => {
        close()
        void send({ requestId: prompt.requestId, outcome: 'cancel' }).catch(() => {})
      },
    }
    this.sudoCard = card
    const block = this.scrollback?.blockManager.blockForAttempt(prompt.attemptId)
    if (block?.status === 'running') card.mount(block.el)
    return close
  }

  private async _reportUnattributedCommand(report: UnattributedCommand): Promise<void> {
    if (report.at !== 'abandon' && report.origin === 'app' && !report.hadSubmitId) {
      // A fresh window did not submit this attempt. The durable ledger can
      // already hold it under the attempt ID even when there is no local token.
      try {
        if (await ledgerEntryExists(this.client, report.attemptId)) return
      } catch (error) {
        log.warn('nocx: could not verify the command in the ledger', {
          attempt: report.attemptId,
          error: String(error),
        })
        return
      }
    }
    if (this._disposed) return
    log.warn('nocx: a command the ledger could not carry', { pane: this.pane.paneId, ...report })
    if (report.at === 'complete') this.scrollback?.blockManager.markUnrecorded(report.attemptId)
  }

  private _openAuthenticatedBlock(attempt: ExecutionAttempt): void {
    if (!this.scrollback) return
    // Arm once when the command's block opens. The prompt boundary and its
    // screen can arrive before completion and block.closed, so neither
    // receipt can start another wait for the same boundary.
    this._screenHandbackAwaitingBoundary = true
    const author =
      (attempt.submitId ? this.ledger?.recordForAttempt(attempt.id)?.author : undefined) ?? 'shell'
    const startAnchor = this.currentScreenAnchor()
    this.scrollback.beginBlock(
      attempt.command || '(empty)',
      this._cwd,
      startAnchor?.row ?? 0,
      author,
      startAnchor ?? undefined,
    )
    this.scrollback.blockManager.bindAttempt(attempt.id)
    const bound = this.scrollback.blockManager.blockForAttempt(attempt.id)
    if (bound !== null) {
      this._registerBlock(attempt.id, bound.el, bound)
      if (this.sudoCard?.attemptId === attempt.id) this.sudoCard.mount(bound.el)
    }
    // THE HOLD THE PARKED ROWS CAME WITHOUT (nocx-4y82c.1.1). A stored-rows
    // response that arrived before this binding was parked without an `upTo`,
    // and the binding drains it with the whole artifact; sizing the body to the
    // painted frame in the same task replaces that paint before a frame shows
    // it, and a quiet command never widens on its own.
    this._widenRunningRowsToScreen()
    const opened = this.scrollback.blockManager.runningBlock
    if (!opened) return
    // Place the block on the frame it opened on (nocx-zg3k3.32): a command
    // that prints nothing sends no later frame, and until one is accepted
    // the rows above its start — the previous command's — would show.
    const openedOn = this._cellModel?.current()
    if (openedOn) {
      this.scrollback.blockManager.acceptOutputStartFrame(openedOn)
      this.scrollback.outputAnchorChanged()
    }
    // NO fit at the open (nocx-2v80t.3.50): the height a command runs at
    // was settled at the prompt, measured from the typed text, before any
    // bytes moved. The running fact arrives AFTER the command's echo for
    // every shell-originated start, so a fit here — the first round of
    // this bead moved one here from the first parsed write — is a resize
    // inside that echo, the corruption this bead exists for. The output
    // path may still shrink the grid to the cap it fails to fit within
    // (refitIfResized's running guard, nocx-zn4d).
    // The block just opened — give it the where-facts known right now and
    // remember the branch it recorded (nocx-9bpeq.16, spec §3).
    this._recordBlockWhere(opened)
    const waiter = attempt.submitId ? this.pendingAgentRuns.get(attempt.submitId) : undefined
    if (attempt.submitId !== undefined && waiter !== undefined) {
      this.pendingAgentRuns.delete(attempt.submitId)
      this.agentRuns.set(opened, waiter)
      // THE SAME WAIT, ADDRESSABLE BY THE ATTEMPT. The block is placed by
      // the bind's proof rather than at this open (ALX-2838): the running
      // fact may reach the renderer BEFORE the command's bytes, so the open
      // says a block exists and never that this step started.
      this.agentRunWaits.set(attempt.id, waiter)
    }
  }

  /** SEAT A PROVEN STEP (ALX-2838). The bind's answer is the proof that this
   *  exact app-owned attempt reached its authenticated Start — `confirmOwnedBind`
   *  waits for that commit, and `phase: bound` is the row it then holds. Only
   *  then may the command's block take the step that ASKED for it, and only
   *  when every identity still agrees: the same bind the submit was typed
   *  for, the correlation token the submit minted, and the action the request
   *  named. Anything else leaves the block as a standalone command — the
   *  honest fallback, never a false nesting.
   *
   *  A `dropped` bind (the close won the race) proves nothing about the start
   *  and is not accepted here; the block's own frozen facts already say how
   *  that command ended. */
  private _confirmAgentSeat(attempt: ExecutionAttempt, ack: LedgerBind): void {
    const wait = this.agentRunWaits.get(attempt.id)
    if (wait === undefined) return
    this.agentRunWaits.delete(attempt.id)
    const seat = wait.origin
    if (seat === undefined || wait.revoked === true) return
    if (ack.phase !== 'bound') return
    // The bind this submission was typed for must still be the pane's, and
    // the start must be the one the submit minted — a successor session's
    // attempt, or a rebind that reused the slot, is a different command.
    if (wait.bind === undefined || !this._bindIsCurrent(wait.bind)) return
    if (attempt.submitId === undefined || attempt.submitId !== wait.submitId) return
    const block = this.scrollback?.blockManager.blockForAttempt(attempt.id)
    if (block === null || block === undefined) return
    const startedAt = attempt.startedAt === undefined ? NaN : Date.parse(attempt.startedAt)
    if (Number.isFinite(startedAt)) block.stepStartedAt = startedAt
    this.scrollback?.blockManager.seatActionBlock(block, seat.turnEntryId, seat.actionEntryId)
  }

  /** The run tool's renderer half (nocx-tjppv): submit a command through
   *  the SAME orchestration a person's Enter runs — ledger record, running
   *  block, lifecycle attempt, paste+CR delivery — with the agent's author
   *  (design §3.1) and WITHOUT the keyboard handoff (ADR-0020 decision 1:
   *  the agent never takes the user's keys; the lane is a session of its
   *  own). The backend never writes to the PTY (design §2.1): the bytes go
   *  out the same route a person's line takes, never a direct
   *  session.write from the backend. Resolves when the block the runtime's
   *  authenticated start opened — keyed to this submission by its submit
   *  token — freezes, with the completed run body: the entry id (the
   *  app-owned ledger record id, minted at submit by the ordinary path),
   *  the exit status and a window of the output.
   *
   *  THE BLOCK STAYS, AND IT IS NOT A SECOND COPY OF THE ANSWER'S TOOL-CALL
   *  LINE (nocx-shxv0). Two surfaces now show that this command happened,
   *  so the ownership is stated rather than left to be discovered:
   *
   *    - This BLOCK owns the command: its text, its output, its exit
   *      status, its ledger entry. The command really ran in the lane, the
   *      ledger says so, and a command that ran with no block would be an
   *      input surface with no visible record — the exact thing the module
   *      header of run-command.ts refuses.
   *    - The ANSWER's tool-call line owns WHEN: it says the assistant
   *      reached for `run` at this point in its answer, and it carries no
   *      command text and no output. It cannot drift from the block,
   *      because it restates nothing the block holds.
   *
   *  What was wrong before was not that the block existed — it was that the
   *  answer had no element for the call, so the block was the only trace
   *  and it necessarily appended BELOW an answer that was already
   *  streaming. Deleting the block would have hidden a real command to fix
   *  a rendering-order defect. */
  submitAgentCommand(
    command: string,
    requestId?: string,
    signal?: AbortSignal,
    origin?: RunRequestOrigin | null,
  ): Promise<AgentRunCompletion> {
    if (command === '') {
      return Promise.reject(new Error('run: an empty command is a bare newline, not an execution'))
    }
    if (signal?.aborted) {
      return Promise.reject(new Error('submission expired before execution'))
    }
    // Promise.withResolvers needs ES2024 and this project targets ES2021,
    // so the resolvers are captured via the executor form (the same trade
    // host-key-controller.ts makes).
    let resolve!: (run: AgentRunCompletion) => void
    let reject!: (reason: unknown) => void
    const promise = new Promise<AgentRunCompletion>((done, fail) => {
      resolve = done
      reject = fail
    })
    let openedSubmitId: string | null = null
    let openedLedgerId: number | null = null
    let writeStarted = false
    let cancellationHandled = false
    let acceptedAttemptId: string | null = null
    let withdrawalSent = false
    const submissionBind = this._bind
    const submissionLedger = this.ledger
    let refused: string | null = null
    /** The step this submission may be seated in, if it named one. */
    const seat = origin ?? undefined
    // ONE wait object for the whole submission: the withdrawal can arrive
    // before the submit has minted its token, and a copy taken afterwards
    // would lose that flag — the exact way a revoked step kept its claim.
    const wait: AgentRunWait = { ledgerId: -1, stopped: false, resolve, reject }
    if (seat !== undefined) {
      wait.origin = seat
      wait.bind = this._currentBind()
    }
    const cleanupCancelled = (): void => {
      if (openedSubmitId !== null) submissionBind.pendingAgentRuns.delete(openedSubmitId)
      if (openedLedgerId !== null) {
        submissionBind.runEntryIds.delete(openedLedgerId)
        if (submissionLedger?.withdraw(openedLedgerId) && this.ledger === submissionLedger) {
          this.pushTitle()
        }
      }
    }
    const stopObservingAdmission = (): void => {
      if (openedSubmitId !== null) submissionBind.pendingAgentAdmissions.delete(openedSubmitId)
    }
    const revokeUnsent = (): void => {
      if (withdrawalSent || acceptedAttemptId === null || this._bind !== submissionBind) return
      withdrawalSent = true
      stopObservingAdmission()
      const id = acceptedAttemptId
      void new LifecycleClient(this.client.dispatcher)
        .abandonAttempt(id)
        .catch((error: unknown) => {
          log.warn('nocx: the unsent command reservation could not be withdrawn', { id, error })
        })
    }
    const observeAdmission = (id: string): void => {
      acceptedAttemptId = id
      if (cancellationHandled) revokeUnsent()
    }
    /** The command will not be seated in its step — and nothing else about
     *  it changes. A withdrawn request loses only the right to ATTACH its
     *  block; the bytes that are already out keep running, and the same
     *  command arriving as another action later opens a block of its own
     *  instead of taking this step's place. */
    const revokeSeat = (): void => {
      if (seat === undefined) return
      wait.revoked = true
      this.scrollback?.blockManager.dropActionSeat(seat.turnEntryId, seat.actionEntryId)
    }
    const cancel = (): void => {
      // A WITHDRAWAL AFTER THE WRITE IS STILL A WITHDRAWAL OF THE SEAT
      // (ALX-2838). Before this, a cancel that found `writeStarted` returned
      // as though it had been answered, and the command — pasted, Enter
      // still on its way, start not yet proved — kept a claim on the step,
      // so it could take the seat and show somebody else's step as its own.
      // Whether paste/Enter go out is decided by `beforeWrite` below, and
      // only by it.
      revokeSeat()
      if (writeStarted || cancellationHandled) return
      cancellationHandled = true
      cleanupCancelled()
      // A still-pending submit response will revoke this exact reservation
      // as soon as it supplies the coordinator's attempt ID.
      revokeUnsent()
      reject(new Error('submission expired before execution'))
    }
    // THE LANE'S ANSWER, NOT A SILENT SWALLOW (ALX-2836). A refused submission
    // never reaches the pty, so the run is answered with the sentence the
    // backend's run resolver turns into the model's tool result. Refusal can
    // land synchronously (no ready prompt) or after the attempt's round trip;
    // both end here, and the maps are cleaned only when they were filled.
    const refuse = (reason: string, definitive = true): void => {
      refused = reason
      cancellationHandled = true
      revokeSeat()
      cleanupCancelled()
      if (definitive) stopObservingAdmission()
      else revokeUnsent()
      reject(new Error(reason))
    }
    const { ledgerId, submitId } = this.submitShellCommand({
      doc: command,
      recordLine: command,
      author: 'agent',
      requestId,
      takeKeys: false,
      admission: {
        refused: refuse,
        accepted: (id) => {
          observeAdmission(id)
          return !cancellationHandled
        },
      },
      beforeWrite: () => {
        if (signal?.aborted) {
          cancel()
          return false
        }
        return !cancellationHandled
      },
      sendLine: (d) => {
        // Mark the synchronous hand-off to the pane queue, before the
        // first sendIntent can start its writer. Later outcomes cannot
        // turn this submission back into one that was never handed off.
        writeStarted = true
        stopObservingAdmission()
        this.sendIntent({ kind: 'paste', payload: d })
        this.sendIntent({ kind: 'key', payload: 'enter' })
      },
    })
    openedSubmitId = submitId
    openedLedgerId = ledgerId
    if (refused !== null) {
      // Refused before the maps above existed: the promise is already
      // rejected, and there is no waiter or slot to leave behind.
      cleanupCancelled()
      return promise
    }
    if (ledgerId === null || submitId === null) {
      reject(
        new Error('run: the submission could not open a record — the agent lane is not usable'),
      )
      return promise
    }
    wait.ledgerId = ledgerId
    wait.submitId = submitId
    submissionBind.pendingAgentRuns.set(submitId, wait)
    submissionBind.pendingAgentAdmissions.set(submitId, observeAdmission)
    // The slot the store's answer lands in. Opened HERE, at the submit,
    // because the ack can arrive before the block finishes freezing and a
    // slot created at the freeze would miss it.
    submissionBind.runEntryIds.set(ledgerId, { entryId: null, waiting: null })
    if (cancellationHandled) cleanupCancelled()
    if (signal) {
      signal.addEventListener('abort', cancel, { once: true })
      if (signal.aborted) cancel()
    }
    return promise
  }

  /** The rows this entry currently holds, whether it is a live record or a
   *  restored element. This is the one place the two lives meet for paging. */
  private _storedRowsOf(
    entryId: string,
    live = this.scrollback?.blockManager.blockForAttempt(entryId),
  ): StoredBlockRows | undefined {
    return live?.storedRows ?? this._restoredRows.get(entryId)
  }

  /** The mounted element for an entry, live or restored. */
  private _blockElement(entryId: string, knownLive?: BlockRecord | null): HTMLElement | null {
    const sb = this.scrollback
    if (!sb) return null
    const indexed = this._blockIndex.get(entryId)
    if (indexed !== undefined) {
      if (indexed.element.isConnected) return indexed.element
      this._blockIndex.delete(entryId)
    }
    const live = knownLive === undefined ? sb.blockManager.blockForAttempt(entryId) : knownLive
    if (live) {
      this._blockIndex.set(entryId, { element: live.el, record: live })
      return live.el
    }
    // Register a block that arrived without its creation door telling us —
    // a restored element nested under a turn, a record whose element was
    // replaced by a freeze. The walk is the repair, never the normal lookup.
    // It covers the whole pane so a live ask seated in the summoned overlay
    // is the same block the restore would otherwise draw a second time.
    const root = this._paneTarget ?? sb.scrollbackInner
    for (const el of root.querySelectorAll<HTMLElement>('.cmd-block[data-entry-id]')) {
      if (el.dataset.entryId === entryId) {
        this._blockIndex.set(entryId, { element: el })
        return el
      }
    }
    return null
  }

  /** Record where a block lives. Called where a block is created (a live
   *  attempt binding) and where one is restored (top-level or nested). */
  private _registerBlock(entryId: string, element: HTMLElement, record?: BlockRecord): void {
    this._blockIndex.set(entryId, { element, record })
  }

  /** Register a restored block. A rows descriptor is kept even when it is
   *  EMPTY: an open command with zero rows yet is exactly the one revalidation
   *  must see grow (ADR-8rt54tx2). */
  private _registerRestoredBlock(
    entryId: string,
    element: HTMLElement,
    rows?: StoredBlockRows,
  ): void {
    this._registerBlock(entryId, element)
    if (rows !== undefined) this._restoredRows.set(entryId, rows)
  }

  /** How urgent one entry's read is: what is on screen first (0), then the
   *  transcript newest to oldest. The queue re-reads this at every decision,
   *  so a block that scrolls into view outranks one that has not. */
  private _rowReadPriority(entryId: string): number {
    const sb = this.scrollback
    const el = this._blockElement(entryId)
    if (!sb || !el) return Number.MAX_SAFE_INTEGER
    const area = sb.scrollbackArea.getBoundingClientRect()
    const rect = el.getBoundingClientRect()
    if (rect.bottom > area.top && rect.top < area.bottom) return 0
    const root = sb.scrollbackInner
    if (this._rowReadOrderRoot !== root) {
      this._rowReadOrderObserver?.disconnect()
      this._rowReadOrderRoot = root
      this._rowReadOrderDirty = true
      this._rowReadOrderObserver = new MutationObserver(() => {
        this._rowReadOrder.clear()
        this._rowReadOrderDirty = true
      })
      this._rowReadOrderObserver.observe(root, { childList: true })
    }
    // A restore or freeze can ask for priority in the same task as its DOM
    // change, before the observer's callback has had a chance to run.
    if (this._rowReadOrderObserver!.takeRecords().length > 0) this._rowReadOrderDirty = true
    if (this._rowReadOrderDirty) {
      const blocks = root.querySelectorAll<HTMLElement>(':scope > .cmd-block')
      this._rowReadOrder.clear()
      blocks.forEach((block, index) => this._rowReadOrder.set(block, blocks.length - index))
      this._rowReadOrderDirty = false
    }
    return this._rowReadOrder.get(el) ?? Number.MAX_SAFE_INTEGER
  }

  /** The page a refresh should ask for, or undefined for a block small enough
   *  to read whole. A grown block asks for its newest rows; the same page
   *  slides as the command prints, so a 5000-row command never re-reads its
   *  whole body on every growth notification. */
  private _refreshWindow(
    entryId: string,
    geometry?: StoredBlocksRange,
  ): { fromRow: number; rowLimit: number } | undefined {
    const rows = this._storedRowsOf(entryId)
    const rowCount = geometry?.rowCount ?? rows?.rowCount
    if (rows === undefined || rowCount === undefined || rowCount <= LAZY_BLOCK_ROWS) {
      return undefined
    }
    const end = geometry?.endRow ?? rows.endRow ?? (rows.lastRow ?? rows.firstRow ?? 0) + 1
    const retained = retainedOutputRanges({ ...rows, ...geometry })
    if (rows.lines.length > 0) {
      // A LIVE block must not skip rows between coalesced growth reads: ask
      // from the row after the last retained row painted up to the end the
      // metadata reports NOW. With no fresher geometry, ask to the server's
      // page limit and let the completion's own demand loop continue.
      const from = rows.lines[rows.lines.length - 1].from + 1
      const limit = geometry?.endRow !== undefined ? Math.min(10_000, end - from) : 10_000
      return { fromRow: from, rowLimit: Math.max(1, limit) }
    }
    // No body in hand: the reconnect gave it back, or the restore has not
    // asked yet. Take the newest page of the LAST retained run — a capped
    // block's tail run, not the count-derived end of a head-only guess.
    const lastRange = retained?.[retained.length - 1]
    const first = Math.max(rows.outputStartRow ?? 0, lastRange?.from ?? rows.firstRow ?? 0)
    const last = (lastRange?.to ?? end) - 1
    const from = Math.max(first, last - BLOCK_ROWS_PAGE + 1)
    return { fromRow: from, rowLimit: Math.max(1, Math.min(BLOCK_ROWS_PAGE, last - from + 1)) }
  }

  /** Read a refresh with the growth rule: an open large block's page limit
   *  comes from the end its metadata reports now, never from the cached
   *  end (ADR-ywzcpbqe). A frozen/small block needs no metadata first. */
  private async _readBlockRowsForRefresh(
    entryId: string,
    current: StoredBlockRows | undefined,
    known?: BlockRowsMetadata,
  ): Promise<BlockRowsRead> {
    let metadata = known
    // FRESH GEOMETRY BEFORE THE WINDOW (ADR-8rt54tx2). A block cached below
    // the lazy threshold can cross it while disconnected; deciding from the
    // cached 100 rows would send a whole-body read past 400. An open block
    // also needs the end its metadata reports now, not the cached end.
    if (metadata === undefined && current?.sealed === false) {
      try {
        metadata = (await blockRowsMetadataForEntry(this.client, entryId)) ?? undefined
      } catch (err) {
        log.warn("nocx: a block's growth geometry could not be read", {
          entry: entryId,
          error: String(err),
        })
      }
    }
    const window = this._refreshWindow(entryId, metadata?.geometry ?? undefined)
    if (metadata !== undefined) {
      return blockRowsForEntryWithMetadata(this.client, entryId, metadata, window, () =>
        this._rowReadPriority(entryId),
      )
    }
    return blockRowsForEntry(this.client, entryId, window, () => this._rowReadPriority(entryId))
  }

  /** Paint a read into whichever owner holds the block: a BlockRecord when
   *  the block is live, the element itself when it is restored. */
  private _paintBlockRows(entryId: string, rows: StoredBlockRows, reset = false): void {
    const sb = this.scrollback
    if (!sb || this._disposed) return
    const rec = sb.blockManager.blockForAttempt(entryId)
    const marker = rec?.el ?? this._blockElement(entryId)
    if (marker !== null && marker !== undefined) {
      // The e2e waits on this: a reconnect's give-back is a state a test can
      // observe before it measures the reservation it just created.
      if (reset) marker.dataset.rowsReset = 'true'
      else delete marker.dataset.rowsReset
    }
    if (rec) {
      sb.settleAround(() => {
        sb.blockManager.applyStoredRows(entryId, rows, undefined, reset)
        sb.scrollToBottomIfFollowing()
      })
      return
    }
    const el = this._blockElement(entryId)
    if (!el) return
    this._registerBlock(entryId, el)
    // EVERY PAINT GOES THROUGH THE ONE SETTLE (ADR-8rt54tx2, #779). A
    // revalidation landing above a scrolled-up reader must move neither their
    // row nor their scroll position; the live-record branch has always done
    // this, and a restored element is content in the same transcript.
    sb.settleAround(() => {
      this._restoredRows.set(entryId, rows)
      sb.blockManager.paintStoredRows(el, rows)
    })
  }

  /** Finish only the chain this read still owns. A rebind clears ownership,
   *  so its old completion can neither paint nor release a newer read. */
  private _finishBlockRowsRead(
    entryId: string,
    read: Promise<void>,
    kind: 'page' | 'refresh',
    painted = false,
  ): void | Promise<void> {
    if (this._blockRowsInFlight.get(entryId) !== read) return
    this._blockRowsInFlight.delete(entryId)
    // Alternate sustained growth with viewport demand. A refresh may yield to
    // one page, whose completion then carries the queued growth forward.
    if (
      kind === 'refresh' &&
      !this._disposed &&
      this._active &&
      this._blockRowsPagePending.delete(entryId)
    ) {
      this._loadVisibleBlockRows()
      const page = this._blockRowsInFlight.get(entryId)
      if (page) return page
    }
    if (this._blockRowsRefreshPending.delete(entryId)) {
      return this._refreshBlockRows(entryId)
    }
    const demanded = this._blockRowsPagePending.delete(entryId)
    if (!this._disposed && this._active && (painted || demanded)) this._loadVisibleBlockRows()
  }

  /** Ask for one viewport page through the same per-entry owner as refreshes.
   *  Different entries still share the connection's priority queue. */
  private _requestBlockRowsPage(entryId: string, fromRow: number, rowLimit: number): void {
    if (this._blockRowsInFlight.has(entryId)) {
      this._blockRowsPagePending.add(entryId)
      return
    }
    let painted = false
    const tracked = blockRowsForEntry(this.client, entryId, { fromRow, rowLimit }, () =>
      this._rowReadPriority(entryId),
    )
      .then((read) => {
        if (this._disposed || !this._active || this._blockRowsInFlight.get(entryId) !== tracked)
          return
        if (read.kind === 'rows') {
          this._paintBlockRows(
            entryId,
            mergeStoredBlockRows(this._storedRowsOf(entryId), read.rows),
          )
          painted = true
        } else if (read.kind === 'unreadable') {
          log.warn("nocx: a block's stored rows could not be read", {
            entry: entryId,
            reason: read.reason,
          })
        }
      })
      .finally(() => this._finishBlockRowsRead(entryId, tracked, 'page', painted))
    this._blockRowsInFlight.set(entryId, tracked)
  }

  /** The geometry a loaded block claims, comparable with the metadata a
   *  reconnect reads. A block whose stored rows grew while disconnected has a
   *  different key even when it is small (ADR-y45sp41c). */
  private _rowsGeometryKey(rows: StoredBlockRows | undefined): string | null {
    if (rows === undefined || rows.rowCount === undefined) return null
    const ranges = (rows.retainedRanges ?? []).map((rr) => `${rr.from}-${rr.to}`).join(',')
    return [
      rows.artifactVersion ?? '',
      rows.firstRow ?? 0,
      rows.lastRow ?? 0,
      rows.endRow ?? 0,
      rows.rowCount,
      ranges,
    ].join('|')
  }

  /** One entry's metadata geometry in the same spelling. */
  private _rangeGeometryKey(
    version: string,
    range: {
      firstRow: number
      lastRow: number
      endRow: number
      rowCount: number
      retainedRanges: readonly { from: number; to: number }[]
    } | null,
  ): string | null {
    if (range === null) return null
    return [
      version,
      range.firstRow,
      range.lastRow,
      range.endRow,
      range.rowCount,
      range.retainedRanges.map((rr) => `${rr.from}-${rr.to}`).join(','),
    ].join('|')
  }

  /** Every mounted block is re-validated against its durable metadata after a
   *  reconnect, small blocks included. Notifications are not replayed, so a
   *  command that grew while the socket was down would otherwise keep its
   *  cached rows and look complete (ADR-y45sp41c). Metadata is read one block
   *  at a time: small answers still must not become five hundred frames. */
  private async _revalidateMountedBlockRows(entryIds: string[]): Promise<void> {
    const origin = this._currentBind()
    const ordered = [...entryIds].sort(
      (a, b) => this._rowReadPriority(a) - this._rowReadPriority(b),
    )
    for (const entryId of ordered) {
      if (this._disposed || !this._active || !this._bindIsCurrent(origin)) return
      // A block with no cached rows is already being read by the reconnect's
      // own refresh; there is no geometry to compare it with.
      const cached = this._storedRowsOf(entryId)
      if (cached === undefined) continue
      let meta
      try {
        meta = await blockRowsMetadataForEntry(this.client, entryId)
      } catch (err) {
        log.warn("nocx: a block's durable geometry could not be read", {
          entry: entryId,
          error: String(err),
        })
        continue
      }
      if (this._disposed || !this._active || !this._bindIsCurrent(origin)) return
      if (meta === null) continue
      const latest = this._storedRowsOf(entryId)
      const current = this._rowsGeometryKey(latest)
      const durable = this._rangeGeometryKey(meta.version, meta.geometry)
      if (current !== durable) {
        // A concurrent page/refresh may have replaced this metadata's basis.
        // Re-read instead of giving that newer cache an older geometry hint.
        void this._refreshBlockRows(entryId, false, latest === cached ? meta : undefined)
      }
    }
  }

  /** Fill what the person can see: a block near the viewport whose page has
   *  not arrived asks for the rows around the visible line. Every block
   *  already reserves its height from the metadata, so this paints into space
   *  that was there before the page was and nothing moves (ADR-y45sp41c). */
  private _loadVisibleBlockRows(): void {
    const sb = this.scrollback
    if (!sb || this._disposed) return
    const area = sb.scrollbackArea
    const areaRect = area.getBoundingClientRect()
    // Keep the record, not just its id: looking each one up again scans the
    // entire live transcript for every restored entry and every later block.
    const entries = new Map<string, BlockRecord | null>()
    for (const entryId of this._restoredRows.keys()) entries.set(entryId, null)
    for (const entryId of this._blockIndex.keys()) entries.set(entryId, null)
    for (const block of sb.blockManager.blocks) {
      if (block.attemptId) entries.set(block.attemptId, block)
    }
    for (const [entryId, live] of entries) {
      const rows = this._storedRowsOf(entryId, live)
      if (rows === undefined || rows.rowCount === undefined) continue
      const retained = retainedOutputRanges(rows)
      const loaded = loadedRowRanges(rows.lines)
      const missing = missingRowRanges(retained, loaded)
      if (missing.length === 0) continue
      const el = this._blockElement(entryId, live)
      if (!el) continue
      const rect = el.getBoundingClientRect()
      // One viewport of lookahead: a block the person is about to scroll to
      // is worth one page, and no block further away competes with the
      // visible one.
      const margin = areaRect.height
      if (rect.bottom < areaRect.top - margin || rect.top > areaRect.bottom + margin) continue
      // The demand loop must not depend on an element the painter may have
      // removed (ADR-ywzcpbqe). A block with geometry but no body yet still
      // has a place in the transcript, and its first page is still missing.
      const output = el.querySelector<HTMLElement>(':scope > .cmd-output')
      const stated = Number.parseFloat(getComputedStyle(el).getPropertyValue('--term-cell-height'))
      const pitch = Number.isFinite(stated) && stated > 0 ? stated : 18
      const first = retained[0]?.from ?? rows.firstRow ?? 0
      const last = (retained[retained.length - 1]?.to ?? first + 1) - 1
      const outRect = output?.getBoundingClientRect() ?? rect
      const topOffset = Math.max(0, Math.floor((areaRect.top - outRect.top) / pitch))
      const bottomOffset = Math.max(0, Math.floor((areaRect.bottom - outRect.top) / pitch))
      // ONE MAPPING between visual position and stream index, the one the
      // painter lays rows out with: a compressed cap gap maps to the first
      // row of the tail, not to its visual offset (ADR-ywzcpbqe).
      const topRow = streamRowAtVisualOffset(rows, topOffset)
      const bottomRow = streamRowAtVisualOffset(rows, bottomOffset)
      const visibleMissing = missing.find((range) => range.to > topRow && range.from <= bottomRow)
      const target = Math.max(first, Math.min(last, topRow))
      if (
        visibleMissing !== undefined &&
        (target < visibleMissing.from || target >= visibleMissing.to)
      ) {
        // The top of the viewport is over a loaded row but the missing range
        // below it is what the person can see; ask at its near edge.
        const page = nextPageForRows(retained, loaded, visibleMissing.from, BLOCK_ROWS_PAGE)
        if (page === null) continue
        this._requestBlockRowsPage(entryId, page.fromRow, page.rowLimit)
        continue
      }
      // WHAT IS MISSING, not what is between the first and last loaded row.
      const page = nextPageForRows(retained, loaded, target, BLOCK_ROWS_PAGE)
      if (page === null) continue
      this._requestBlockRowsPage(entryId, page.fromRow, page.rowLimit)
    }
  }

  /** Watch the scroller: the transcript's pages follow the person's
   *  position, so a page is fetched when its block comes near the viewport
   *  rather than all of them at reconnect. */
  private _installLazyRows(): void {
    const area = this.scrollback?.scrollbackArea
    if (!area) return
    this._lazyScrollUnsub?.()
    const onScroll = (): void => {
      if (this._lazyScrollRaf !== null) return
      this._lazyScrollRaf = requestAnimationFrame(() => {
        this._lazyScrollRaf = null
        this._loadVisibleBlockRows()
      })
    }
    area.addEventListener('scroll', onScroll, { passive: true })
    this._lazyScrollUnsub = () => {
      area.removeEventListener('scroll', onScroll)
      if (this._lazyScrollRaf !== null) {
        cancelAnimationFrame(this._lazyScrollRaf)
        this._lazyScrollRaf = null
      }
    }
  }

  /** Fetch one entry's stored rows, paint them, and follow the tail —
   *  everything a block.grew/block.closed notification's delivery does.
   *  Repeated growth notifications share one in-flight read and set one
   *  pending refresh. block.closed marks that same follow-up final, and
   *  `_ensureBlockRows` waits for the whole chain instead of reading
   *  `.cmd-output` before the final stored rows are ready. The pending flag
   *  is state, not a timer, so the last growth cannot be dropped. */
  private _refreshBlockRows(
    entryId: string,
    final = false,
    known?: BlockRowsMetadata,
  ): Promise<void> {
    if (final) {
      const closing = this._blockRowsFinalPending.get(entryId)
      if (closing) {
        // A SECOND close for one block means its stored rows changed after
        // the read the first one asked for — a late output start written to
        // an artifact that was already sealed (nocx-4y82c.1.11). The card
        // must read again, or it keeps the echo it froze; the read in flight
        // was asked for before that write.
        this._blockRowsRefreshPending.add(entryId)
        return closing
      }
    }

    const active = this._blockRowsInFlight.get(entryId)
    if (active) {
      this._blockRowsRefreshPending.add(entryId)
      if (!final) return active
      // The closing request shares the pending follow-up rather than
      // creating another read after a growth burst.
      this._blockRowsFinalPending.set(entryId, active)
      const clearFinalPending = (): void => {
        if (this._blockRowsFinalPending.get(entryId) === active) {
          this._blockRowsFinalPending.delete(entryId)
        }
      }
      void active.then(clearFinalPending, clearFinalPending)
      return active
    }

    this._blockRowsRefreshPending.delete(entryId)
    const current = this._storedRowsOf(entryId)
    const fetch: Promise<void> = this._readBlockRowsForRefresh(entryId, current, known).then(
      (read) => {
        if (this._disposed || this._blockRowsInFlight.get(entryId) !== tracked) return
        const sb = this.scrollback
        if (!sb) return
        // `absent` is the store keeping no rows for this block — nothing to
        // paint, and nothing wrong. `unreadable` is output that did not reach
        // the pane, and it is SAID, on the block and in the log, never drawn
        // as an empty body (nocx-2v80t.3.27). Only the newest read for the
        // entry may say it: an older fetch failing after a newer one was
        // dispatched is not the block's current truth.
        if (read.kind === 'absent') return
        if (read.kind === 'unreadable') {
          log.warn("nocx: a block's stored rows could not be read", {
            entry: entryId,
            reason: read.reason,
          })
          if (
            this._blockRowsInFlight.get(entryId) === tracked &&
            !this._blockRowsRefreshPending.has(entryId)
          ) {
            sb.blockManager.markRowsUnreadable(entryId, read.reason)
          }
          return
        }
        // A paged read is one WINDOW of the block, never the whole body: join
        // it with what is already painted so a growth notification that names
        // the newest rows cannot blank the pages above them (ADR-y45sp41c).
        const rows = mergeStoredBlockRows(this._storedRowsOf(entryId) ?? current, read.rows)
        // A RESTORED block has no BlockRecord: applyStoredRows would park its
        // rows in a queue nothing flushes. It lives in _restoredRows and is
        // painted through the element's own door (ADR-8rt54tx2).
        if (sb.blockManager.blockForAttempt(entryId) === null && this._restoredRows.has(entryId)) {
          this._paintBlockRows(entryId, rows)
          this._loadVisibleBlockRows()
          return
        }
        if (!this._active) {
          sb.blockManager.applyStoredRows(entryId, rows)
          return
        }
        // The rows arrive asynchronously, well after the block that owns
        // them has already been laid out — a running block's own live
        // growth is followed inline (controller.ts's own height guard), but
        // this delivery is a SEPARATE mutation the controller does not see
        // on its own. Without holding the tail around it, a block that grows
        // once its stream lands pushes the viewport away from the tail a
        // person was following, silently (nocx-2v80t.3.19).
        //
        // ONE DOOR, AND NOTHING ANIMATED (owner, 2026-11-08: "like Warp, no
        // animation"). A running block's rows land above the live end, where
        // the push down and the scroll that follows cancel for every row on
        // screen; a frozen block's late rows land above the fold and cost the
        // person nothing either. Both are applied and the tail re-pinned in one
        // task, so the frame that paints shows the new rows where they will
        // stay — ScrollbackController.settleAtTail is the whole rule.
        //
        // A running block's rows are also bounded by the screen this pane has
        // painted: the record is written when a row leaves the emulator's
        // screen, and the frame showing it gone can still be in flight, so the
        // delivery may name rows this pane is still painting in the grid below.
        // The pending frame is painted first and the rows past it are held
        // (BlockManager.applyStoredRows's `upTo`), which is what keeps the body
        // one continuous run of rows.
        // ONE OWNER OF "WHICH BLOCK HOLDS THE GRID" (nocx-4y82c.1.1): liveBlock
        // — the block the live container is inside — not the running slot. The
        // logical freeze clears the slot while the card still owns the grid, and
        // a delivery landing in that window must still be held against the
        // painted screen (an unbound running block is that same block, before
        // its attempt is named).
        const live = sb.blockManager.liveBlock
        if (live !== null && (live.attemptId === entryId || live.attemptId === undefined)) {
          // THE HOLD IS THIS DELIVERY'S ANSWER ABOUT THE LIVE SCREEN, asked
          // after the frame in flight has been painted, and null when there is
          // no live screen to answer for (`_rowsTheScreenPassed`) — in which
          // case the body takes every row the record holds, in this same paint.
          // e2e/connection-overlay.spec.ts: a record delivered across a daemon
          // cut used to be held against the screen the pane had before it, and
          // the block kept the eight rows that screen had passed out of
          // forty-one for the rest of the command.
          this._flushPendingPaint()
          const upTo = this._rowsTheScreenPassed(live)
          sb.settleAround(() => {
            sb.blockManager.applyStoredRows(entryId, rows, upTo)
            sb.scrollToBottomIfFollowing()
          })
        } else {
          sb.settleAround(() => {
            sb.blockManager.applyStoredRows(entryId, rows)
            sb.scrollToBottomIfFollowing()
          })
        }
        // ONE DEMAND LOOP: a growth read that brought only part of the new
        // rows does not wait for another notification. The viewport decides
        // what is still missing (ADR-ywzcpbqe).
        this._loadVisibleBlockRows()
      },
    )
    const tracked = fetch.finally(() => this._finishBlockRowsRead(entryId, tracked, 'refresh'))
    this._blockRowsInFlight.set(entryId, tracked)
    if (final) {
      this._blockRowsFinalPending.set(entryId, tracked)
      const clearFinalPending = (): void => {
        if (this._blockRowsFinalPending.get(entryId) === tracked) {
          this._blockRowsFinalPending.delete(entryId)
        }
      }
      void tracked.then(clearFinalPending, clearFinalPending)
    }
    return tracked
  }

  /** Guarantee this record's stored rows are being asked for, and answer
   *  once the asking is done — successfully or not; `_refreshBlockRows`
   *  itself decides what a failed or empty answer paints, if anything.
   *  Reuses the chain a notification already started. `block.closed` asks
   *  for a final read before closing the block; if a growth read is active,
   *  the chain includes its queued follow-up. Resolves at once when none is
   *  in flight and the record already carries rows, and starts its own only
   *  when neither is true (a block closed with no read behind it: one the
   *  store did not keep, or a completion that carried no fence). */
  private _ensureBlockRows(entryId: string, rec: BlockRecord): Promise<void> {
    // A queued close chain outranks its older growth read, even when the
    // record already holds rows: block.closed names the final artifact.
    const closing = this._blockRowsFinalPending.get(entryId)
    if (closing) return closing
    // Otherwise the active chain comes first. A close received during that
    // read marks its one pending follow-up final before the block freezes.
    const inFlight = this._blockRowsInFlight.get(entryId)
    if (inFlight) return inFlight
    if (rec.storedRows) return Promise.resolve()
    return this._refreshBlockRows(entryId)
  }

  /** A block's VISUAL freeze landed (onBlockFrozen): its output rows are
   *  fixed in the DOM. Resolve the agent-run completion wait whose block
   *  this is — the same object the submission's beginBlock returned, so a
   *  freeze resolves exactly the waiter whose command finished. The window
   *  contract (design §4.4): total is the block's output line count, the
   *  renderer clamps the text to the wire bound and states how much more
   *  the block holds — never a silent truncation. */
  private _onBlockFrozen(rec: BlockRecord): void {
    // The freeze REPLACED the running element; the index must point at the
    // new one or it keeps the detached element (and its rows) alive.
    if (rec.attemptId !== undefined) this._registerBlock(rec.attemptId, rec.el, rec)
    // A newer freeze is a different owner, and it cannot inherit an ask the
    // person made over the previous one.
    this._pendingAutomaticAttachment = null
    this._lastFrozenBlock = rec
    const attempt = rec.attemptId === undefined ? undefined : this.lifecycle.attempt(rec.attemptId)
    if (attempt === undefined && this.lifecycle.state.kind !== 'prompt_ready') {
      this._screenHandbackAwaitingBoundary = true
    }
    // The freeze REPLACED rec.el with a freshly built element that knows
    // nothing about home or branch (createCommandBlock takes neither) —
    // restate them from what this block recorded at submit (nocx-9bpeq.16,
    // spec §3), then ask the branch source again: a settled command may
    // have moved the branch (`git checkout`) without moving the cwd.
    setBlockWhere(rec.el, { home: this.currentHome(), branch: this._blockBranch.get(rec.id) })
    this._requestBranchAfterSettle()
    // A completed command's prompt bytes are not live screen output. The
    // authenticated command start (or the fallback above) holds the
    // attachment closed until promptBoundary's ordered write barrier lands.
    this.refreshGrant(rec.el)

    const waiter = this.agentRuns.get(rec)
    if (!waiter) return
    this.agentRuns.delete(rec)
    // The proof can no longer arrive for a command that has ended, and a
    // wait left here would be the one seat nothing could ever fill.
    if (rec.attemptId !== undefined) this.agentRunWaits.delete(rec.attemptId)
    // A close starts the final artifact read, which may still be in flight.
    // Wait for its model, never for DOM paint: hidden panes deliberately
    // defer that presentation until they return.
    const buildBody = (): Omit<AgentRunCompletion, 'entryId'> => {
      const all = rec.storedRows ? storedBlockRowsText(rec.storedRows) : blockOutputText(rec.el)
      const lines = all.split('\n')
      let end = 0
      let chars = 0
      for (; end < lines.length; end++) {
        const next = chars + lines[end].length + (end > 0 ? 1 : 0)
        if (next > MAX_RUN_OUTPUT_WINDOW_CHARS) break
        chars = next
      }
      return {
        exitCode: rec.exitCode,
        // `AgentRunCompletion.status` deliberately has no 'cancelled' of its
        // own (run-command.ts): "the stopped fact is explicit renderer
        // evidence and is never inferred from the exit code" is the SAME
        // separation nocx-9bpeq.19 draws for the block header, the other
        // direction — the model reads the raw exit-code truth (nonzero, so
        // 'failure') plus `stopped` below, rather than one word standing in
        // for both facts the way the header's `data-outcome` does.
        status:
          rec.status === 'running'
            ? ('unknown' as const)
            : rec.status === 'cancelled'
              ? ('failure' as const)
              : rec.status,
        stopped: waiter.stopped,
        total: lines.length,
        start: 0,
        end,
        text: lines.slice(0, end).join('\n'),
      }
    }
    const rowsReady = rec.attemptId ? this._ensureBlockRows(rec.attemptId, rec) : Promise.resolve()
    // Output that could not be read is an ERROR to the model, never empty
    // text (nocx-2v80t.3.27): a command that printed and a command that
    // printed nothing must not answer alike, and the cause travels with it.
    const settle = (entryId: string): void => {
      if (rec.rowsUnreadable !== undefined) {
        waiter.reject(
          new Error(`run: the command's output could not be read — ${rec.rowsUnreadable}`),
        )
        return
      }
      waiter.resolve({ entryId, ...buildBody() })
    }
    // A cancelled block completed exactly like any other — its backend
    // history.recorded receipt already ran — so it waits for the stored
    // entry the same way success/failure do; only 'entered'/'unknown' never
    // got one.
    if (rec.status !== 'success' && rec.status !== 'failure' && rec.status !== 'cancelled') {
      this.runEntryIds.delete(waiter.ledgerId)
      void rowsReady.then(() => settle(''))
      return
    }
    void Promise.all([this.storedEntryId(waiter.ledgerId), rowsReady]).then(([entryId]) => {
      settle(entryId)
    })
  }

  /**
   * The STORE's entry id for one of this pane's own records, waited for.
   *
   * The renderer mints a record at submit and the store mints the row at
   * authenticated lifecycle completion. The two ids exist at different
   * moments and only the second one means anything to anybody else. The
   * history.recorded receipt may land before the visual freeze or after it —
   * the record goes out on authenticated completion while the freeze waits
   * for its fence — so this is a rendezvous rather than a read.
   *
   * Resolves with '' when the store wrote no row: History is off, or the
   * record was dropped. That is a real state and it is not an error — the
   * command ran — so it is answered as "no entry" and the relation that
   * would have hung off it is simply not written.
   *
   * It always settles, which is what makes the wait safe: history.recorded
   * answers with the entry id or an empty id when no row was written, and a
   * socket too dead to carry the receipt is one too dead to carry the
   * resolution this feeds.
   */
  private bindHistoryAttempt(attemptId: string, ledgerId: number): void {
    this.attemptEntryIds.set(attemptId, ledgerId)
    const early = this.earlyHistoryReceipts.get(attemptId)
    if (early === undefined) return
    this.earlyHistoryReceipts.delete(attemptId)
    this.settleStoredEntry(ledgerId, early.entryId)
  }

  private settleStoredEntry(ledgerId: number, entryId: string): void {
    const slot = this.runEntryIds.get(ledgerId)
    if (slot === undefined) return
    slot.entryId = entryId
    slot.waiting?.(entryId)
  }

  private storedEntryId(ledgerId: number): Promise<string> {
    const slot = this.runEntryIds.get(ledgerId)
    if (slot === undefined) return Promise.resolve('')
    if (slot.entryId !== null) {
      this.runEntryIds.delete(ledgerId)
      return Promise.resolve(slot.entryId)
    }
    return new Promise<string>((done) => {
      slot.waiting = (entryId: string) => {
        this.runEntryIds.delete(ledgerId)
        done(entryId)
      }
    })
  }

  // ── the after-submit receipt (ADR-0021, the receipt round) ──────────────

  /** The history.recorded receipt crossed: paint the block with what was
   *  stored and, when captures came back, attach the receipt to THAT block.
   *  The block identity was captured at onComplete time; a block that is
   *  gone by now (cleared scrollback, disposed tab, or never frozen) drops
   *  the receipt silently. */
  private attachRecordedAck(
    _recId: number,
    block: BlockRecord | null | undefined,
    ack: HistoryRecorded,
  ): void {
    if (!block) return
    const blockEl = block.el
    // A disconnected element means the scrollback was cleared or the tab
    // disposed; the capture died with them on the backend anyway, so the
    // receipt goes with it.
    if (!blockEl.isConnected || !blockEl.classList.contains('cmd-block')) return
    // Still logically running: the completion has not landed for this
    // record at all, and nothing here can attach to a block that has not
    // finished.
    if (block.status === 'running') return
    // FINISHED, BUT NOT YET REDRAWN. This used to read the DOM class, which
    // is a different question and the wrong one: the logical freeze lands on
    // the authenticated completion while the visual freeze waits for the
    // fence bytes — nothing bounds that wait (nocx-2v80t.3.2) — and until
    // the sighting arrives the element
    // still says cmd-block-running. So a block that had finished perfectly
    // well was refused, and the receipt was dropped in silence — no retry,
    // nothing in the UI, nothing in the log. For a user: run a command
    // carrying a key, have the backend capture it, and watch nothing offer
    // to save it. It surfaced as one webkit e2e failure in five CI runs,
    // where a cold first render widened the window enough for the ack to
    // land inside it (nocx-ggha).
    //
    // Parked rather than applied, because the visual freeze REPLACES el and
    // would discard anything written now. The card freeze runs this the
    // instant the boundary lands, and the re-entry passes the check above.
    if (blockEl.classList.contains('cmd-block-running')) {
      block.afterVisualFreeze = () => this.attachRecordedAck(_recId, block, ack)
      return
    }
    const redactions: Redaction[] = ack.redactions
    if (redactions.length > 0) {
      renderRecordedCommand(blockEl, ack.maskedCommand, redactions)
      this.refreshGrant(blockEl)
    }
    const captures: Capture[] = ack.captures
    if (captures.length === 0) return
    // One receipt per block: a re-recorded block replaces its own, never
    // anybody else's.
    this.receipts.get(blockEl)?.destroy()
    this.receiptBlockEl = blockEl
    for (const c of ack.captures) {
      this.receiptChipSpans.set(c.id, { start: c.redaction.start, end: c.redaction.end })
      this.receiptChipBlocks.set(c.id, blockEl)
    }
    const receipt = new BlockReceipt(
      ack.captures.map((c) => ({
        captureId: c.id,
        kindLabel: KIND_LABELS[c.redaction.kind],
        maskedValue:
          c.redaction.prefix !== '' || c.redaction.suffix !== ''
            ? `${c.redaction.prefix}...${c.redaction.suffix}`
            : '***',
        suggestedName: c.suggestedName,
      })),
      {
        onSaveAll: (rows) => void this.saveReceiptRows(receipt, blockEl, rows),
        onDismiss: (captureId) => void this.dismissReceiptRow(receipt, blockEl, captureId),
        onHover: (captureId) => this.emphasiseChip(captureId),
        onExitReview: () => this.editor?.focus(),
      },
      blockReceiptLabels(),
    )
    this.receipts.set(blockEl, receipt)
    this.receipt = receipt
    receipt.mount(blockEl)
  }

  /** A receipt is finished with (every row saved or dismissed): forget it,
   *  and hand `receipt` to whichever one is still open, newest first. */
  private retireReceipt(blockEl: HTMLElement): void {
    this.receipts.delete(blockEl)
    if (this.receiptBlockEl === blockEl) this.receiptBlockEl = null
    let newest: BlockReceipt | null = null
    let newestEl: HTMLElement | null = null
    for (const [el, r] of this.receipts) {
      newest = r
      newestEl = el
    }
    this.receipt = newest
    if (this.receiptBlockEl === null) this.receiptBlockEl = newestEl
  }

  /** Tear every receipt down — the tab is going away, and the backend
   *  destroys its captures on the same event. */
  private destroyReceipt(): void {
    for (const r of this.receipts.values()) r.destroy()
    this.receipts.clear()
    this.receipt = null
    this.receiptBlockEl = null
    this.receiptChipSpans.clear()
    this.receiptChipBlocks.clear()
  }

  /** The receipt's primary action: settle every row still in play. The
   *  capture id is the idempotency key — a partial failure keeps the row
   *  and a retry of the SAME id finishes the owed rewrite without minting
   *  a second secret. The name shown is the RESPONSE's, never the one
   *  sent. */
  private async saveReceiptRows(
    receipt: BlockReceipt,
    blockEl: HTMLElement,
    rows: ReadonlyArray<{ captureId: string; name: string }>,
  ): Promise<void> {
    // Saving into a vault that does not exist yet cannot work, and the
    // receipt is the moment the person actually wants one — sending them to
    // Settings to come back afterwards guarantees they will not, and the
    // capture dies meanwhile. So Save sets the vault up first: silently when
    // the machine has an OS key, otherwise through the vault layer's own
    // setup dialog, which then owns the rest of the flow.
    if (!(await this.ensureVaultForSave())) return
    for (const row of rows) {
      if (!this.vault) continue
      try {
        const res = await this.vault.captureSave({ captureId: row.captureId, name: row.name })
        if (res.partial) {
          showToast({
            level: 'warning',
            message: t(
              'terminal.secrets.savedPartial',
              '{name} saved, but the history rewrite is still owed — retry to finish it.',
              { name: `"${res.name}"` },
            ),
          })
          receipt.markFailed(
            row.captureId,
            `"${res.name}" is saved — the history rewrite is still owed; retry to finish it`,
          )
          continue
        }
        showToast({
          level: 'success',
          message: t('terminal.secrets.storedName', 'Stored {name} in the vault.', {
            name: `"${res.name}"`,
          }),
        })
        if (receipt.removeRow(row.captureId)) this.retireReceipt(blockEl)
      } catch (err) {
        // A capture the backend no longer holds cannot be retried, so the
        // row must go rather than sit there offering an action that will
        // fail every time. Anything else is worth another attempt.
        if (isCaptureGone(err)) {
          showToast({
            level: 'warning',
            message: t(
              'terminal.secrets.offerGone',
              'This offer is no longer held — the command stays stored masked.',
            ),
          })
          if (receipt.removeRow(row.captureId)) this.retireReceipt(blockEl)
          continue
        }
        showToast({
          level: 'danger',
          message: t(
            'terminal.secrets.saveFailed',
            'Could not save the secret — the command stays stored masked.',
          ),
        })
        receipt.markFailed(row.captureId, 'could not save — try again')
      }
    }
  }

  /** Make the vault able to receive a secret, or say why it cannot.
   *
   *  Returns true when the save may proceed. False means the flow moved
   *  somewhere else — the setup dialog is up, or the vault is locked — and
   *  the receipt stays as it is, so the same Save finishes the job once the
   *  person comes back. */
  private async ensureVaultForSave(): Promise<boolean> {
    if (!this.vault) return false
    let status
    try {
      status = await this.vault.status()
    } catch {
      return true // let the save itself report the real failure
    }
    if (status.state === 'unsealed') return true
    if (status.state === 'sealed') {
      showToast({
        level: 'warning',
        message: t('terminal.secrets.unlockVault', 'Unlock the vault to save this key.'),
      })
      return false
    }
    // Setting up needs a passphrase, and a passphrase needs a dialog the
    // vault layer owns. The receipt survives it.
    //
    // There used to be a branch above this one: where the OS keystore was
    // writable, `vault.setup({})` set the vault up silently and the save went
    // straight through. That mode is gone (ADR-0050 step 1) — it put the root
    // key in the keychain, minted no recovery code, and left the person with
    // no second way in — so every machine reaches the dialog now.
    this.hooks.onSetupVault?.()
    return false
  }

  /** A row's drop control: dismiss that capture (and suppress its
   *  fingerprint for the session). A failed dismiss keeps the row. */
  private async dismissReceiptRow(
    receipt: BlockReceipt,
    blockEl: HTMLElement,
    captureId: string,
  ): Promise<void> {
    if (!this.vault) return
    try {
      await this.vault.captureDismiss(captureId)
      if (receipt.removeRow(captureId)) this.retireReceipt(blockEl)
      // Say what the refusal actually means. Dismissing suppresses THIS
      // value for the rest of the application session, so the same key in
      // the same command will not ask again — a consequence worth stating
      // once rather than letting it read as the feature having broken.
      showToast({
        level: 'info',
        message: t(
          'terminal.secrets.dismissedSession',
          'Dismissed — this key will not be offered again in this session.',
        ),
      })
    } catch (err) {
      if (isCaptureGone(err)) {
        // Already gone: the user's intent is satisfied either way.
        if (receipt.removeRow(captureId)) this.retireReceipt(blockEl)
        return
      }
      showToast({
        level: 'danger',
        message: t('terminal.secrets.dismissFailed', 'Could not dismiss the offer — try again.'),
      })
    }
  }

  /** Hovering a receipt row emphasises that row's chip in the block's
   *  command line — and only that one. Chips carry their redaction span
   *  (data-redaction-start/end), stamped by renderRecordedCommand; the
   *  receipt row carries the capture id, mapped back here to the span. */
  private emphasiseChip(captureId: string | null): void {
    const blockEl =
      captureId === null ? this.receiptBlockEl : (this.receiptChipBlocks.get(captureId) ?? null)
    if (!blockEl) return
    const span = captureId === null ? undefined : this.receiptChipSpans.get(captureId)
    const chips = blockEl.querySelectorAll<HTMLElement>('.ui-secret-chip[data-redaction-start]')
    for (const chip of chips) {
      const matches =
        span !== undefined &&
        chip.dataset.redactionStart === String(span.start) &&
        chip.dataset.redactionEnd === String(span.end)
      chip.classList.toggle('ui-secret-chip--emphasised', matches)
    }
  }

  /** A submit was refused: an unresolved name or a sealed vault must not
   *  silently send a broken line (ADR-0021). The report lands where the
   *  user is looking; the editor's beforeSubmit seam kept the draft. The
   *  sealed case is rare — the dispatcher's unlock seam normally raises the
   *  prompt and retries; reaching here means it was cancelled or absent. */
  private reportSubmitFailure(failure: {
    reason: 'unresolved' | 'sealed' | 'error'
    names?: ReadonlyArray<string>
    message?: string
  }): void {
    if (failure.reason === 'unresolved') {
      const names = (failure.names ?? []).join(', ')
      showToast({
        level: 'danger',
        message:
          failure.names?.length === 1
            ? t(
                'terminal.secrets.unknownName',
                'Unknown secret: {names}. The command was not sent.',
                {
                  names,
                },
              )
            : t(
                'terminal.secrets.unknownNames',
                'Unknown secrets: {names}. The command was not sent.',
                {
                  names,
                },
              ),
      })
      return
    }
    if (failure.reason === 'sealed') {
      showToast({
        level: 'danger',
        message: t(
          'terminal.secrets.vaultLocked',
          'The vault is locked. Unlock it and run the command again.',
        ),
      })
      return
    }
    showToast({
      level: 'danger',
      message:
        failure.message ??
        t('terminal.secrets.resolveFailed', 'Could not resolve the command. It was not sent.'),
    })
  }
}
