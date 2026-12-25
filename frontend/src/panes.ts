import type { StepInspection } from './scrollback/step-inspection'
// ═══════════════════════════════════════════════════════════════════════════
// Pane and PaneManager — chrome and lifecycle over a model the BACKEND owns.
//
// Pane is chrome-only: it owns the pane element, display state, and delegates
// content lifecycle to a PaneContent instance. It implements PaneHost so
// content can push title, tooltip, attention, and close requests upward.
//
// PaneManager USED TO OWN THE ORDERED MODEL, and does not any more
// (nocx-isoph.4, design §4.1). The order, the membership and the decoration
// come from LayoutStore, which holds what the backend answered; this class
// asks for a change, renders the answer, and decides none of them. What is
// left here is chrome: which element is mounted, which pane is focused, and
// the MRU stack behind Cmd-W.
//
// THE MRU IS DELIBERATELY STILL HERE, and it is the one thing in this file
// that looks like state the epic should have moved. It is not: a window is a
// VIEWPORT (§10), so "which tab is in front" is a fact about a viewport and
// not about the chain — two windows on one workspace have two answers, and a
// stored one would be a fact with two owners the moment multi-window lands
// (nocx-mgbjx). §4.5's stored list says the same by omission: colour, name,
// position, pinned, layout, workspace_id, seen-mark, and no "active".
// ═══════════════════════════════════════════════════════════════════════════

import { type SessionHandle, type WSClient } from './ipc'
import { isProvenSessionAbsence } from './connection/session-claim'
import type { SessionEntry } from './generated/sessions.inventory'
import type { LiveSession, SessionsLiveResult } from './generated/sessions.live'
import { detectAgentStatus, type AgentStatus } from './agent-status'
import {
  paneIndicator,
  sameChildren,
  type PaneActivity,
  type PaneActivitySource,
  type DriverState,
  type PaneChild,
} from './pane-observation'
import { connectionObserves, type ConnectionCondition } from './connection-condition'
import { startWakeReporter, type WakeObservation } from './wake-report'
import { WorkFinishedWatch } from './pane-work-finished'
import { type ClipboardAccess, type ClipboardGate } from './clipboard'
import type { ClipboardBanner } from './banner'
import type { ProfileClient, SSHProfile } from './profiles'
import { adoptAliasProfile, parseQuickConnect } from './profiles'
import { findConnectionCollisions } from './connection-collisions'
import type { AliasSnapshot } from './quick-connect-assembly'
import { connectionLabel } from './connection-label'
import { thisMachineName } from './machine-name'
import { cardQuote } from './overview/overview-model'
import { NotifyClient } from './notify-client'
import { showToast } from './ui/toast'
import { showConfirm } from './ui/dialog'
import { confirmLabels } from './i18n/kit-labels'
import {
  showTabEditDialog,
  showWorkspaceCreateDialog,
  showWorkspaceEditDialog,
} from './name-colour-dialog'
import type {
  CwdObservation,
  OverviewPaneFacts,
  OverviewPort,
  OverviewSnapshot,
  ProcessObservation,
} from './overview/overview-port'
import { LayoutStore } from './layout/layout-store'
import type { PaneRoute } from './layout/layout-store'
import type { UIStateClient } from './uistate-client'
import { tabLabel } from './layout/tab-label'
import { stripOrder } from './layout/strip-order'
import { lineageOrder } from './layout/strip-tree'
import { workspaceAxis, type GroupAxis } from './layout/strip-groups'
import { isWorkspaceColour } from './layout/workspace-colours'
import { workspaceActionRows, type WorkspaceMenuRow } from './workspace-menu'
import { uuidv7 } from './layout/uuid7'
import { restoreOnStartup } from './restore-setting'
import type { Pane as PaneRow, Workspace as WorkspaceRow } from './generated/layout.read'
import { leftRunningMessage, liveDescendants, type LineageNode } from './lineage'
import { closingTabMessage, closingWorkspaceMessage, type WorkspaceMember } from './live-work'
import { log } from './log'
import { t, tPlural } from './i18n/locale-model'
import type { TabStrip } from './tab-strip'
import type {
  PaneHost,
  PaneContent,
  ContentDescriptor,
  ContentViewport,
  ActiveOrigin,
  SurfaceType,
} from './pane-content'
import { SURFACE_TERMINAL } from './pane-content'
import type { SnippetProviderDeps } from './snippets/snippet-provider'
import {
  LiveSessionUncertainError,
  TerminalContent,
  type HostKeyErrorEvidence,
  type HelperConsentAskEvidence,
  type HelperConsentAnswer,
  type PaneIdentity,
} from './terminal-content'
import type { SessionHomeSource } from './where/session-home'
import type { BranchSource } from './where/branch-source'
import type { OutputRecordingSource } from './integration/status'

// ═══════════════════════════════════════════════════════════════════════════
// Pane — chrome and lifecycle, delegates content to PaneContent
// ═══════════════════════════════════════════════════════════════════════════

export class Pane implements PaneHost {
  readonly id: number
  /** THE PANE'S ONE IDENTITY: a UUIDv7 minted once per pane and never reused
   *  (nocx-tsajw, then nocx-isoph.4 §7). It is the id the layout chain stores,
   *  the id lifecycle history scopes its captures to, and the id
   *  secrets.paneClosed names when they die — one identity, not one per seam.
   *  Chrome keeps its own numeric id for the DOM; this one is what crosses the
   *  wire, and it is durable: it must survive a restart, so it cannot come
   *  from a backend instance. */
  readonly wireId: string
  readonly pane = document.createElement('div')

  /** Model-level descriptor: surface type, singleton key, restore info. */
  readonly descriptor: ContentDescriptor

  readonly content: PaneContent

  // ── Display state (read by TabStrip via PaneView) ─────────────────────

  private _active = false
  onDisplayChange: (() => void) | null = null

  private _title = ''
  /** The last COMPOSED title the content pushed (`programTitle ||
   *  runningCommandTitle || cwdTitle`), before the default-title
   *  fallback. Deliberately not called `_programTitle`: that name was a
   *  lie — the field holds whatever the content composed, which is
   *  usually a filesystem path. The program's own title arrives
   *  separately, through updateProgramTitle. */
  private _pushedTitle = ''
  private _hasActivity = false
  /** What an ENROLLED pane's driver last said its screen was inviting
   *  (nocx-szb40.3), or null for a pane nobody enrolled — which is almost
   *  every pane. Never derived here: it is classified in the backend, where
   *  the grid lives, and arrives as session.observationChanged. */
  private _observation: DriverState | null = null
  /** The child agents this pane's agent has spawned, as the pane's own chrome
   *  named them (nocx-o1v0h). Empty for almost every pane. Like the
   *  observation it is never derived here — the backend reads them off the
   *  live grid and they arrive on the same notification.
   *
   *  Unlike the indicator, these are NOT withdrawn when the host stops
   *  answering. The indicator is a call to act, so asserting it over a dead
   *  pipe sends somebody to answer something that cannot be delivered; a
   *  child row calls nobody — it says what the pane's screen last showed, and
   *  it goes away when the observation does. */
  private _observationChildren: readonly PaneChild[] = []
  private _connection: ConnectionCondition = 'reachable'
  /** Whether the content has declared its opening over (PaneHost.
   *  contentSettled). Output before that is the pane starting up, not
   *  something the user missed. */
  private _settled = false
  /** The tab's stored decoration, as the backend last answered. Never
   *  decided here — see setTabDecoration. */
  private _tabName: string | null = null
  /** The program's own title, kept separate from the composed tab title. */
  private _programTitle = ''
  private _colour: string | null = null
  private _pinned = false
  private _groupKey = ''
  private _depth = 0
  private _agentStatus: AgentStatus | null = null
  /** The settle window between "this pane looks idle" and "its work
   *  finished" (nocx-n3nfg, notification design §3.4). The pane owns the
   *  STATUS; the watch owns only the timer over it, so the two are not two
   *  copies of one fact. Constructed unconditionally: a surface that is not
   *  a terminal never produces a program title, so its watch never arms. */
  private readonly _workWatch = new WorkFinishedWatch({
    session: () => this.content.lineage?.()?.sessionId ?? null,
    onFinished: (sessionId) => this.onWorkFinished?.(sessionId),
  })
  /** Where a settled pane is reported. Wired by PaneManager, which is the
   *  half of this that holds a client — a Pane is chrome and asks nobody
   *  anything. Read at FIRE time, so a pane whose reporting is rewired
   *  mid-window reports through the new one. */
  onWorkFinished: ((sessionId: string) => void) | null = null
  private _tooltip = ''
  private _subtitle = ''
  private _adoptable = false
  private _onAdopt: (() => void) | null = null
  /** Whether the chain holds a row for this pane, which is what its menu's
   *  Duplicate acts on (setDuplicable). */
  private _duplicable = false
  private _warning = false
  private _warningLabel = ''
  /** This tab's session is on another machine (nocx-1el2h) — pushed in by the
   *  content, which is the only surface that knows where the Enter key goes. */
  private _remote = false
  private _disposed = false
  private _mountAbort = new AbortController()
  // ── B.5 geometry authority ──────────────────────────────────────────
  private _viewportObserver: ResizeObserver | null = null
  private _latestViewport: ContentViewport | null = null
  private _mountStarted = false
  private _starting: Promise<void> | null = null

  constructor(content: PaneContent, descriptor: ContentDescriptor, id: number, wireId: string) {
    this.id = id
    this.wireId = wireId
    this.content = content
    this.descriptor = descriptor

    this.pane.className = 'pane'
    this.pane.id = `pane-${id}`
    // THE WIRE ID, ON THE ELEMENT (ALX-3882). A pane has two identities: the
    // number this layout counts in (`id`) and the id every protocol fact names
    // it by (`wireId` — `pane.connection`, `panes.close`, the open answer). A
    // spec that wanted to pin a fact to a pane could only guess, and one that
    // guessed `active` followed a tab closing onto its neighbour. This is the
    // same class attribute family as `data-session-id` and `data-attempt`:
    // what the pane says about itself, for whoever must read it.
    this.pane.dataset.paneWireId = wireId
    this.pane.setAttribute('role', 'tabpanel')

    // ── Pre-mount target ──────────────────────────────────────────────
    // Hand the pane to the content before mount, so setVisible is
    // meaningful from the first setActive(true) call. setTarget is on the
    // PaneContent interface — every implementation must accept or no-op it.
    content.setTarget(this.pane)
  }

  // ── PaneView conformance ───────────────────────────────────────────────

  get title(): string {
    return this._title
  }

  /**
   * What the strip shows for this tab.
   *
   * THE LABEL IS COMPUTED, NEVER STORED (§4.5): a name the user typed wins,
   * and otherwise the tab is named by its panes — which only works because a
   * pane is named by what is in it (the program's title, else the running
   * command, else the cwd; composed in terminal-content.ts). One pane per tab
   * today, so the list has one member; when a tab can hold several
   * (nocx-8m2x6) the composition moves up to a tab-level view and this getter
   * goes with it.
   *
   * The descriptor's default is the last resort, for a pane one round trip
   * old that has no title yet.
   */
  get displayTitle(): string {
    return (
      tabLabel(this._tabName, [this._title]) ||
      (this.descriptor.defaultTitleKey
        ? t(this.descriptor.defaultTitleKey, this.descriptor.defaultTitle)
        : this.descriptor.defaultTitle)
    )
  }

  /** Whether the composed title came from an OSC program title. */
  get hasProgramTitle(): boolean {
    return this._programTitle !== ''
  }

  /**
   * The decoration the BACKEND stores for the tab this pane is in.
   *
   * Pushed in rather than read out: the Pane has no client and asks nobody —
   * PaneManager renders what LayoutStore holds, and a Pane that could fetch
   * its own colour would be a second reader of one fact.
   */
  setTabDecoration(d: { name: string | null; colour: string | null; pinned: boolean }): void {
    if (this._disposed) return
    if (d.name === this._tabName && d.colour === this._colour && d.pinned === this._pinned) return
    this._tabName = d.name
    this._colour = d.colour
    this._pinned = d.pinned
    this.onDisplayChange?.()
  }

  /**
   * WHERE THE STRIP DRAWS THIS ROW: which group it is under, and how far in
   * (nocx-isoph.5).
   *
   * Pushed in for the same reason the decoration is: a Pane asks nobody
   * anything. PaneManager reads the chain — the workspace the tab is in, and
   * the lineage depth its parents give it — and hands the answer down. Both
   * are projections of what the backend stores; neither is decided here or
   * remembered anywhere else.
   */
  setStripPlacement(placement: { groupKey: string; depth: number }): void {
    if (this._disposed) return
    if (placement.groupKey === this._groupKey && placement.depth === this._depth) return
    this._groupKey = placement.groupKey
    this._depth = placement.depth
    this.onDisplayChange?.()
  }

  get groupKey(): string {
    return this._groupKey
  }

  get depth(): number {
    return this._depth
  }

  get colour(): string | null {
    return this._colour
  }

  get pinned(): boolean {
    return this._pinned
  }

  /** The name the user typed for this pane's tab, or null. Read by the
   *  rename prompt so it opens on what is there. */
  get tabName(): string | null {
    return this._tabName
  }

  get hasActivity(): boolean {
    return this._hasActivity
  }

  /** What this pane is doing, merged from both sources — the enrolled pane's
   *  driver when there is one, the terminal title otherwise. See
   *  pane-observation.ts, which owns the merge. `_agentStatus` below is NOT
   *  this: it is the title's own reading, kept separate because the
   *  work-finished watcher's edge is a claim about the title and must stay
   *  one (its trust class is `heuristic` for that reason). */
  get agentStatus(): PaneActivity | null {
    return (
      paneIndicator(this._observation, this._agentStatus, connectionObserves(this._connection))
        ?.activity ?? null
    )
  }

  /** How strong the evidence behind agentStatus is. `title` is the weaker row
   *  of the provenance table: it may light an indicator and decides nothing. */
  get agentSource(): PaneActivitySource | null {
    return (
      paneIndicator(this._observation, this._agentStatus, connectionObserves(this._connection))
        ?.source ?? null
    )
  }

  get tooltip(): string {
    return this._tooltip
  }

  /**
   * The pane's location, for the strip's optional second line — empty when the first
   * line already says it.
   *
   * The decision cannot be made here. TerminalContent composes the title as
   * `programTitle || runningCommandTitle || cwdTitle` and hands the RESULT to
   * setTitle, so from the pane's side every title looks equally like a name.
   * Only the content knows whether a program (or a command) supplied one, so
   * the content decides and pushes the answer.
   */
  get subtitle(): string {
    return this._subtitle
  }

  /**
   * WHAT IS HAPPENING IN THIS PANE, in one line — the same sentence the
   * overview's card prints, from the same function (`cardQuote`).
   *
   * It is derived here rather than remembered because every fact it reads is
   * live: the ledger's last record, the buffer's last line, whether a
   * full-screen program owns the screen. A stored copy would be stale by the
   * time the strip drew it, and a second derivation would be a second answer
   * — the failure AD-8 is about. The strip asks at display time; the overview
   * asks at snapshot time; both get the rule from one place.
   *
   * Empty for a pane that is not a terminal: a settings surface has no last
   * command and nothing to preview.
   */
  get preview(): string {
    const content = this.content
    if (!(content instanceof TerminalContent)) return ''
    const live = content.liveWork()
    return (
      cardQuote({
        title: this._title || null,
        agentStatus: this._agentStatus,
        runningCommand: live?.command ?? null,
        fullScreen: content.fullScreen(),
        lastBlock: content.lastBlock(),
        lastLine: content.lastOutputLine(),
      }) ?? ''
    )
  }

  get paneId(): string {
    return this.pane.id
  }

  get adoptable(): boolean {
    return this._adoptable
  }

  get onAdopt(): (() => void) | null {
    return this._onAdopt
  }

  /**
   * Whether this row's menu offers Duplicate (nocx-ouru5.1.4): pushed in by
   * PaneManager from whether the chain holds a row for this pane, for the same
   * reason the decoration and the strip placement are — a Pane asks nobody
   * anything, and "is there something to copy" is a question only the model
   * that holds the chain can answer.
   */
  setDuplicable(duplicable: boolean): void {
    if (this._disposed) return
    if (duplicable === this._duplicable) return
    this._duplicable = duplicable
    this.onDisplayChange?.()
  }

  get duplicable(): boolean {
    return this._duplicable
  }

  /** Mark the pane as saveable or not, with the save action. */
  setAdoptState(adoptable: boolean, onAdopt: () => void): void {
    if (this._disposed) return
    this._adoptable = adoptable
    this._onAdopt = adoptable ? onAdopt : null
    this.onDisplayChange?.()
  }

  /** Mark the pane's environment degraded/uncertain (nocx-4t37.2): the one
   *  signal pane chrome may carry. It persists for as long as the session
   *  stays degraded (nocx-5uu5) — the card is the once-per-(shell, reason)
   *  event, and this is the state that outlives it. The capability
   *  statement itself lives in the rail.
   *
   *  The label is what the mark is ABOUT. A mark that cannot say what it
   *  means is a mark people learn to ignore, so the integration status
   *  supplies its own wording rather than the chrome inventing one. */
  setWarningState(warning: boolean, label = ''): void {
    if (this._disposed) return
    if (warning === this._warning && label === this._warningLabel) return
    this._warning = warning
    this._warningLabel = label
    this.onDisplayChange?.()
  }

  get warning(): boolean {
    return this._warning
  }

  /** Whether this tab's session is remote (nocx-1el2h). The pane stores and
   *  republishes it; the strip draws the server mark from it. */
  updateRemote(remote: boolean): void {
    if (this._disposed) return
    if (remote === this._remote) return
    this._remote = remote
    this.onDisplayChange?.()
  }

  get remote(): boolean {
    return this._remote
  }

  get warningLabel(): string {
    return this._warningLabel
  }

  setActive(active: boolean): void {
    this._active = active
    // Visibility crosses the seam through setVisible — the content
    // toggles the 'active' class on its mount target (AD-6 corollary).
    this.content.setVisible(active)
    if (active) {
      this._hasActivity = false
    }
    this.onDisplayChange?.()
  }

  // ── PaneHost ───────────────────────────────────────────────────────────

  setTitle(title: string): void {
    if (this._disposed) return

    this._pushedTitle = title.trim()
    const fallback = this.descriptor.defaultTitleKey
      ? t(this.descriptor.defaultTitleKey, this.descriptor.defaultTitle)
      : this.descriptor.defaultTitle
    const next = this._pushedTitle || fallback
    if (next !== this._title) {
      this._title = next
      this.onDisplayChange?.()
    }
  }

  /** Terminal-content-only: update tooltip from cwd or SSH info.
   *  Not on PaneHost — wired through TerminalContent's constructor. */
  updateTooltip(tooltip: string): void {
    if (this._disposed) return
    this._tooltip = tooltip
    this.onDisplayChange?.()
  }

  /** Terminal-content-only, like updateTooltip: the location line, or '' when the
   *  title already carries it. See the `subtitle` getter. */
  updateSubtitle(subtitle: string): void {
    if (this._disposed) return
    if (subtitle === this._subtitle) return
    this._subtitle = subtitle
    this.onDisplayChange?.()
  }

  requestAttention(): void {
    if (this._disposed) return
    this.markActivity()
  }

  /** The content's opening is over — see PaneHost.contentSettled. Anything
   *  the opening put on the tab is withdrawn here rather than filtered on
   *  the way in: a mark that has to be undone is cheaper to get right than
   *  a rule that has to catch every byte of a shell's start. */
  contentSettled(): void {
    if (this._disposed || this._settled) return
    this._settled = true
    if (!this._hasActivity) return
    this._hasActivity = false
    this.onDisplayChange?.()
  }

  requestClose(): void {
    if (this._disposed) return
    this.onCloseRequested?.()
  }

  /** Terminal-content-only, like updateTooltip: the program's own OSC 0/2
   *  title, delivered separately from the composed display title — the
   *  agent-state classifier keys on THIS, never on the composed title
   *  (which is usually a filesystem path or a command line). A TUI
   *  clearing its title on the way out emits OSC 0/2 with an EMPTY
   *  string; that empty delivery reaches here too and resets the status,
   *  the way an empty title always did.
   *  Wired through TerminalContent's constructor. */
  /** The backend's classification of this pane's screen (nocx-szb40.3).
   *
   *  Pushed by the content, which owns the session handle, exactly as the
   *  program title is. Null when the pane stops being observed — its agent
   *  exited, or the enrolment was withdrawn — and the indicator falls back to
   *  the title's weaker reading rather than holding a stale finding.
   */
  updatePaneObservation(state: DriverState | null, children: readonly PaneChild[] = []): void {
    if (this._disposed) return
    // Two facts, one notification, and the redraw is skipped only when
    // NEITHER moved. A pane whose verdict held while its children changed is
    // exactly the case the strip has to repaint, and comparing only the state
    // would have made the rows go stale the moment they were interesting.
    if (state === this._observation && sameChildren(children, this._observationChildren)) return
    this._observation = state
    this._observationChildren = state === null ? [] : children
    this.onDisplayChange?.()
  }

  /** The child agents this pane's agent spawned, for the strip to draw under
   *  it. Empty for a pane with none and for a pane nobody observes. */
  get agentChildren(): readonly PaneChild[] {
    return this._observationChildren
  }

  /** What the pane says about reaching its host. Kept because the agent
   *  indicator has to STOP asserting what it last observed once the bytes
   *  behind that observation are no longer arriving (pane-observation.ts owns
   *  the rule; this only carries the fact). */
  updateConnectionCondition(condition: ConnectionCondition): void {
    if (this._disposed) return
    if (condition === this._connection) return
    this._connection = condition
    this.onDisplayChange?.()
  }

  updateProgramTitle(programTitle: string): void {
    if (this._disposed) return
    this._programTitle = programTitle.trim()
    this.updateAgentStatus(programTitle)
  }

  /** Called when the content (terminal session) wants the pane closed. */
  onCloseRequested?: () => void

  // ── Lifecycle ─────────────────────────────────────────────────────────

  /** Mount the content into this pane. Called by PaneManager on first
   *  activation, and suppressed after that: mount-once is enforced here at
   *  the seam, not by a private flag inside one implementation (nocx-njrx.2).
   *  The pane is already visible by now — the content received it through
   *  setTarget() in the constructor — so mount and the first viewport
   *  delivery both measure a laid-out element.
   *
   *  Returning the in-flight promise (nocx-8hpdi) ensures that a caller
   *  activating a pane already started in the background (such as boot()
   *  activating a pane adopted by readLayout()) still awaits content.mount()
   *  before calling pane.focus(). */
  start(): Promise<void> {
    if (this._starting !== null) return this._starting
    this._mountStarted = true
    this._starting = this._start()
    return this._starting
  }

  private async _start(): Promise<void> {
    log.info('nocx: Pane.start() called', { id: this.id })
    const mounting = this.content.mount(this.pane, this, this._mountAbort.signal)
    // A terminal can open its PTY during async mount. Deliver the box now,
    // after mount starts but before that open, without waiting on an observer.
    this._deliverViewport()
    await mounting
    // B.5: replay the latest buffered viewport, or measure now if none yet.
    if (this._latestViewport) {
      this.content.viewportChanged(this._latestViewport)
    } else {
      this._deliverViewport()
    }
  }

  focus(): void {
    this.content.focus()
  }

  close(reason?: 'end-session'): void {
    this._disposed = true
    // Cancel three of §3.4's four: the tab is going, so whatever it was
    // about to say about itself is no longer true. The other three cancels
    // are transitions and live in updateAgentStatus.
    this._workWatch.cancel()
    this._mountAbort.abort('pane-closed')
    this._viewportObserver?.disconnect()
    this._viewportObserver = null
    this.onDisplayChange = null
    this.onWorkFinished = null
    this.onCloseRequested = undefined
    this._onAdopt = null
    this.content.dispose(reason)
  }
  // ── Internals ─────────────────────────────────────────────────────────

  private markActivity(): void {
    if (this._disposed) return
    // The pane is still opening: its shell's banner, its rc file and its
    // first prompt are not unread output (PaneHost.contentSettled).
    if (!this._settled) return
    // Only a tab the user is not looking at can hold unread output. Without this
    // guard the flag was set by output arriving in the ACTIVE tab, where nothing
    // renders it — and it survived the switch away, because setActive() clears
    // the flag on activation and not on deactivation. The result: the tab you
    // just left lit up its indicator with nothing having happened in it since.
    if (this._active) return
    if (!this._hasActivity) {
      this._hasActivity = true
      this.onDisplayChange?.()
    }
  }

  private updateAgentStatus(programTitle: string): void {
    if (this._disposed) return
    const next = detectAgentStatus(programTitle)
    if (next === this._agentStatus) return
    const prev = this._agentStatus
    this._agentStatus = next
    // The composed title can already have refreshed the strip before this
    // classification arrives. A program may only set its title once.
    if (this._observation === null) this.onDisplayChange?.()
    // The EDGE, not the value. detectAgentStatus is stateless and answers
    // about one title; "work finished" is a transition held for a while,
    // and pane-work-finished.ts is the state machine over it (design §3.4).
    // The transition is handed over rather than re-derived there, so the
    // pane's status keeps one owner.
    //
    // Nothing here asks whether the tab is active. Suppressing what the
    // person is already looking at is the ROUTER's rule (design §6.1) and
    // it owns it for every other source; deciding it a second time here
    // would be a second owner of "where does this go" — and it would also
    // silence the feed row, which is the half that exists precisely so a
    // person can find out what they missed.
    this._workWatch.edge(prev, next)
    if (next === 'idle' && !this._active) {
      this.markActivity()
    }
  }

  // ── B.5 geometry authority ──────────────────────────────────────────

  /**
   * Start observing the pane element for resize. Called when the pane enters
   * the DOM (PaneManager.addPane). Delivery is synchronous — the browser already
   * batches ResizeObserver entries once per frame — and suppressed after
   * disposal. See the callback for why an extra frame was the bug, not the fix.
   */
  setupViewportObserver(): void {
    if (this._viewportObserver) return
    const observer = new ResizeObserver((entries) => {
      if (this._disposed) return
      const entry = entries[entries.length - 1]
      if (!entry) return
      const { width, height } = entry.contentRect
      // Never send a misleading zero rectangle for hidden/inactive panes (B.5).
      if (width === 0 && height === 0) return
      // Deliver synchronously. ResizeObserver already fires once per frame,
      // after layout and before paint, with pending entries batched — so
      // wrapping this in requestAnimationFrame coalesced nothing the browser
      // had not coalesced already, it only deferred delivery to the NEXT
      // frame. That extra frame IS the one-frame squeeze in nocx-dau: the grid
      // stayed sized for the old rectangle while the pane had already been
      // painted at the new one.
      //
      // Synchronous delivery inside a ResizeObserver callback risks a resize
      // loop when delivery changes the observed element's own box. It does not
      // here: the observer watches this.pane, sized by the flex layout, while
      // delivery ends in the renderer resizing the terminal INSIDE the pane.
      // The pane's contentRect is unaffected, so the callback cannot re-arm
      // itself.
      this._deliverViewport()
    })
    observer.observe(this.pane)
    this._viewportObserver = observer
  }

  /**
   * Measure the pane and deliver the viewport to content, but only after
   * mount has started and before disposal (B.5 delivery rules).
   */
  private _deliverViewport(): void {
    if (this._disposed || !this._mountStarted) return
    const rect = this.pane.getBoundingClientRect()
    if (rect.width === 0 && rect.height === 0) return
    const vp: ContentViewport = { width: rect.width, height: rect.height }
    // Suppress equal consecutive rectangles (B.5) — and a display move is one
    // of them. The device pixel ratio used to sit in this comparison, so the
    // same rectangle on a differently-scaled monitor counted as new and was
    // delivered. Nothing downstream acted on it: the renderer watches its own
    // resolution query and refits inside the viewport it already has, and the
    // fit guard in TerminalContent compares width and height. Placement was
    // announcing a change it did not own and could not deliver (nocx-uus3o).
    const prev = this._latestViewport
    if (prev && prev.width === vp.width && prev.height === vp.height) {
      return
    }
    this._latestViewport = vp
    this.content.viewportChanged(vp)
  }
}

// ═══════════════════════════════════════════════════════════════════════════
// PaneManager — ordered pane model, activation rules, MRU
// ═══════════════════════════════════════════════════════════════════════════

/**
 * Where a dragged row lands, once it has been lifted out of the list.
 *
 * The two arguments are indices in the list BEFORE the removal, and `before`
 * is the half of the target the pointer was over. The −1 is the removal: with
 * the dragged row gone, everything after it has shifted up by one, so a drop
 * below its old place is one slot nearer than it looks.
 *
 * The `before` half is what makes the end of a list reachable at all. Every
 * drop used to mean "in front of the row I hit", so the last slot could only
 * be taken by a row that was already in it, and the bottom row could not be
 * dragged anywhere: the only targets below it were itself.
 */
function insertionIndex(from: number, to: number, before: boolean): number {
  const at = before ? to : to + 1
  return from < at ? at - 1 : at
}

/**
 * The route identity of this machine, the one backend a tab can be on today.
 *
 * The same vocabulary internal/commandnames.LocalRoute uses, and the same
 * string the notify feed stamps into every occurrence's backendId.
 *
 * Exported because the composition root needs it too: a session.focus push
 * carries a session id and nothing else (nocx-jiwq.1), so the backend id it
 * resolves against is THIS backend — and spelling 'local' a second time at
 * that call site would be a second answer to which machine a tab is on.
 */
export const LOCAL_BACKEND_ID = 'local'

/**
 * The sidebar panel a tab remembers (ADR-x7cvh8e1, `nocx-ouru5.1.18`): the
 * view it shows ("" for none) and whether its rail is collapsed.
 *
 * The panel is the TAB's, not the window's, so switching tabs restores the
 * panel each one left behind. Only WHICH view is remembered — never the state
 * inside it, which belongs to the view.
 */
export interface TabPanel {
  readonly view: string
  readonly collapsed: boolean
}

/**
 * WHERE A TAB THE PERSON POINTED AT GOES (nocx-ouru5.1.4).
 *
 * A create's ordinary seat is "beside the tab in front, in the workspace the
 * window shows" and needs no saying. A duplicate's seat is a row the person
 * chose, which may be in another workspace, and it carries the directory the
 * new shell starts in — read from the source pane's own verified report, so
 * the new tab is in the same place rather than merely beside the old one.
 */
interface TabSeat {
  /** The container the tab is minted into — the source's, never the
   *  window's: in the vertical strip every workspace is on screen, and a
   *  duplicate that landed in the front workspace would be a copy of a tab
   *  that is somewhere else. */
  readonly workspaceId: string
  /** The tab this one is seated immediately after. */
  readonly afterTabId: string
  /** Where the new pane's shell starts. Empty means the registry's default,
   *  which is all a create knows before its shell says otherwise. */
  readonly cwd: string
}

export class PaneManager {
  private readonly panes: Pane[] = []
  private readonly stopWakeReporter: () => void
  /** Everything the constructor subscribed to, so `dispose` can let it go.
   *  A window's lifetime is the manager's lifetime: a listener that outlives
   *  the window holds a closure over panes that no longer exist. */
  private readonly subscriptions: (() => void)[] = []
  /** Whether the window this manager served has gone. */
  private _disposed = false
  private nextPaneId = 1
  private activePane: Pane | null = null
  private readonly panesContainer: HTMLElement
  private readonly client: WSClient
  private readonly clipboard: ClipboardAccess
  private readonly gate: ClipboardGate
  private readonly banner: ClipboardBanner
  private readonly profileClient: ProfileClient
  private _initialPaneReady: Promise<void> | undefined
  private tabStrip: TabStrip
  private readonly displayRevisionListeners = new Set<() => void>()
  /** The chain, as the backend last answered. A cache, never an authority. */
  /** The panes this window is NOT showing: what the chain held at boot when
   *  the person asked for a clean start (nocx-yejir).
   *
   *  A SET of ids rather than a flag, and the difference is the whole
   *  correctness of it. A flag would have to be off for the boot and on
   *  again afterwards, and the first re-render after that — the one the
   *  clean start's own new tab causes — would put every stored pane on
   *  screen, which is the opposite of what was asked for. Naming the rows
   *  says exactly what is meant: these were left over, and a row created
   *  afterwards is not one of them and appears like any other.
   *
   *  Empty when restore is on, which is the normal case. */
  private readonly notShown = new Set<string>()
  private readonly layout: LayoutStore
  /**
   * WHICH TAB WAS IN FRONT — read once at boot, written on every activation.
   *
   * It is not in the chain and must not be: the chain says which tabs exist,
   * while "the one I was looking at" is a fact about a VIEWPORT, exactly like
   * `viewedWorkspaceId` above it. It is not in localStorage either — the
   * renderer holding a fact of its own is the arrangement the UI-state
   * document exists to end (ADR-0048).
   */
  private readonly uiState: UIStateClient
  /**
   * Whether the layout store answered at all.
   *
   * False is a real product state: the content store is encrypted and can
   * fail to open, and the transport then refuses every layout method. The
   * degrade is visible — a toast says tabs are not being remembered — because
   * a silent one is a feature that does not exist surviving a release. In
   * that state the renderer opens panes with ids of its own and asks for
   * nothing, which is what it did before this bead.
   */
  private layoutAvailable = false
  /** Panes the chain is KNOWN to hold, which is only ever true once the
   *  backend has answered. It is what tells "this row went away" apart from
   *  "this create has not landed yet" and from a view pane that was never in
   *  the chain at all. */
  private readonly registered = new Set<string>()
  /**
   * THE TAB THIS WINDOW ASKED FOR, for a create whose answer has not come back
   * (nocx-ouru5.1.3).
   *
   * A pane's row reaches the cache one round trip after the tab is minted, and
   * the seat of the NEXT create is "immediately after the tab in front". Two
   * creates in the same turn — a second Cmd+T before the first answer — would
   * otherwise resolve that seat through the cache, find nothing, and seat the
   * second tab at the head of the strip. The renderer knows what it asked for,
   * so it remembers it here: the tab id `openTab` minted for a pane, dropped
   * as soon as the chain answers (the cache outranks it from then on, because
   * a pane can be MOVED to another tab).
   */
  private readonly tabIdOfCreatedPane = new Map<string, string>()
  /** Duplicate rows wait for the layout read that supplies their neighbours' positions. */
  private readonly pendingDuplicateRows = new Set<string>()
  private pendingDuplicateActivation: { pane: Pane; started: Promise<void> } | null = null

  /** Panels this window has chosen and the tab's row has not confirmed yet
   *  (ADR-x7cvh8e1). See `setActiveTabPanel`: a write is a round trip and a
   *  person can switch tabs inside it.
   *
   *  Each entry carries the SEQUENCE of the write that put it there, so a
   *  completion or a refusal clears only its own entry: two choices on one
   *  tab before the first answer lands must leave the SECOND one pending,
   *  or the first answer would undo a click the person just made. */
  private readonly unconfirmedPanels = new Map<string, { panel: TabPanel; seq: number }>()
  /** Panel choices whose tab row does not exist yet — a create is in flight.
   *  The tab shows the choice now (through `unconfirmedPanels`); the WRITE
   *  waits for the row, and `flushPanelsAwaitingRow` sends it when the chain
   *  carries it. Keyed by tab id, which the renderer minted. */
  private readonly panelsAwaitingRow = new Map<string, { panel: TabPanel; seq: number }>()
  /** One counter for every panel write, so a completion knows which entry is
   *  its own. Monotonic for the window's lifetime; it never wraps in any
   *  reachable number of clicks. */
  private panelWriteSeq = 0
  /**
   * THE SAVED CONNECTIONS, read once before the chain is drawn.
   *
   * A CACHE and never an authority: it answers exactly one question — which
   * saved connection a stored endpoint names — so that a restored ssh pane
   * reconnects the way it was opened, with that connection's port, auth
   * bindings and jump host, rather than as a bare host the far end has to
   * guess the rest of.
   *
   * It is read BEFORE the layout, and that ordering is not an optimisation.
   * Adoption is synchronous — a row becomes a pane in the turn the store
   * hands it over — and boot then chooses which tab is in front from the
   * panes that exist. A lookup awaited inside adoption would make an ssh
   * pane appear after that choice, so the tab a person left in front would
   * never be the one they came back to.
   *
   * Empty is a legitimate answer and not a failure: a pane opened on a plain
   * host or an ssh-config alias never had a profile, and reopens through
   * ~/.ssh/config exactly as it was opened.
   */
  private savedProfiles: SSHProfile[] = []

  /**
   * WHAT THE COORDINATOR IS STILL RUNNING, indexed by the pane it is the pipe
   * of — read once, before the chain is drawn (design D5, §5).
   *
   * The backend outlives this window now, so a row the chain brings back may
   * still have its process on the other side. `sessions.live` is the only
   * answer to that question: the renderer's own session map is process memory
   * and a window that has just started holds none.
   *
   * READ BEFORE THE LAYOUT, for the same reason the saved connections are:
   * adoption happens inside the read's own change notification, so anything a
   * restored pane needs has to be in hand before the read begins.
   *
   * AN ENTRY IS CONSUMED WHEN IT IS CLAIMED (see adoptionFor). One client owns
   * a session at a time (D8) and one session is one pane's pipe, so a second
   * pane must never be handed the same entry — it would take the session off
   * the pane that had just adopted it.
   *
   * Empty is the ordinary answer: a cold coordinator holds nothing, and so
   * does one whose sessions all ended. A backend that could not answer is NOT
   * this map's empty state (nocx-3an1s.1.5) — `liveInventoryUnavailable`
   * carries that, and a pane whose session it could not rule out keeps the
   * pane and a retry instead of opening a fresh shell.
   */
  private readonly liveByPane = new Map<string, LiveSession>()
  private helperUpdateRecovery: NonNullable<SessionsLiveResult['helperUpdateRecovery']> = {}
  /**
   * Whether the last `sessions.live` read FAILED, as distinct from answering
   * that the coordinator holds nothing (nocx-3an1s.1.5).
   *
   * The distinction is the defect this flag exists for. An empty map is an
   * answer; a failed read is a question nobody answered, and the two used to
   * be the same value here — so a single transient failure during a restore
   * sent every pane down the "nothing to reclaim" path and opened a
   * replacement shell over a live one.
   */
  private liveInventoryUnavailable = false
  /** One in-flight re-read, shared by every pane whose adoption was uncertain.
   *  A restore mounts its panes one after another; each asks the same
   *  question, and it must cost one round trip rather than one per pane. */
  private liveInventoryRefresh: Promise<boolean> | null = null
  /** The last helper inventory, keyed by the backend session id. */
  private readonly helperSessions = new Map<string, SessionEntry>()
  /** One in-flight read; concurrent overview opens share it. */
  private helperInventoryRequest: Promise<void> | null = null
  /** Inventory changes redraw the overview without making it own a cache. */
  private readonly helperInventoryListeners = new Set<() => void>()
  /** The endpoints this turn has yet to report as not reconnected, and
   *  whether the report is already scheduled. One statement per turn, not
   *  one per pane: four stored connections behind a host that is not
   *  answering used to mean four toasts. */
  private readonly notReconnected = new Set<string>()
  private notReconnectedScheduled: ReturnType<typeof setTimeout> | null = null
  /** Whether a row the chain hands over becomes a pane. False only while a
   *  CLEAN START reads the chain (readLayoutWithoutAdopting): the rows are
   *  learnt, and none of them is opened. */
  private adopting = true
  private readonly bar: HTMLElement
  private readonly verticalHost: HTMLElement
  /** MRU stack: most-recently-activated pane ids. */
  private readonly recentPaneIds: number[] = []
  /**
   * WHICH WORKSPACE THIS WINDOW IS SHOWING, and why it is here rather than in
   * the chain (tabs/panes design §10).
   *
   * A window is a VIEWPORT, not a container: it shows one workspace at a time
   * and owns no tabs. So "which one is in front" is a fact about a viewport,
   * exactly like the MRU stack above it — two windows on one profile have two
   * answers, and a stored one would be a fact with two owners the moment
   * multi-window lands (nocx-mgbjx). §4.5's stored list agrees by omission.
   *
   * Null means "whatever the default is", which is also the fallback whenever
   * this names a workspace that has since gone. It is set by switching, and
   * by activating a pane that belongs to a different workspace — a Cmd-W that
   * lands on the MRU pane elsewhere moves the window with it, or the person
   * would be typing into a tab the strip is not showing.
   */
  private viewedWorkspaceId: string | null = null
  /** Called when an SSH connection fails because the vault is sealed. */
  onVaultSealed?: () => void
  /** Called when an SSH connection fails because the host key is unknown
   *  or changed. Resolves true only after explicit trust; the content then
   *  retries the same open. */
  onHostKeyError?: (evidence: HostKeyErrorEvidence, signal: AbortSignal) => Promise<boolean>
  /** Called when an SSH connection needs a person's choice of integration
   *  method for this HOST before it may proceed (ADR-0069's connect-time ask;
   *  the mode is the host's since ADR-727g63tr decision 1). Resolves with the
   *  chosen method — plus a sentence when the backend could not remember it —
   *  and the content then retries the same open, putting the sentence in the
   *  pane's head. null means declined or cancelled. */
  onHelperConsentAsk?: (
    ask: HelperConsentAskEvidence,
    signal: AbortSignal,
  ) => Promise<HelperConsentAnswer | null>
  /** The strip's "show all workspaces" button was pressed. Wired by main.tsx
   *  to the overview controller's `open` — the surface's lifetime belongs to
   *  the composition root, and a PaneManager that owned an overlay would be
   *  holding a second thing that decides what is on screen. */
  onOpenOverview?: () => void
  /** Called when the reference picker's setup offer is activated and the
   *  machine has no OS key: the vault layer owns the setup dialog, so the
   *  hook raises it (wired by main.tsx to vaultController.openSetup). */
  onSetupVault?: () => void

  /** The prompt picker's "Add a secret…" row — opens Settings → Secrets
   *  with the add dialog up. */
  onCreateSecret?: (name: string) => void
  /** Open Settings → Agents, where the answering model is chosen. */
  onOpenAgentSettings?: () => void
  /** The approval receipt's second action: open Settings → Assistant
   *  permissions,
   *  where standing answers are managed (nocx-2019q). Beside onOpenAgentSettings for
   *  the one page that governs what it is about — and wired by main.tsx. */
  onManagePermissions?: () => void
  /** Open the saved connection's editor on its host-integration field — the
   *  far helper axis's `host-settings` action (ADR-727g63tr decision 2).
   *  Wired by main.tsx to the Settings tab's connection editor. */
  onOpenHostSettings?: (profileId: string) => void
  /** Called when the user performs a UI action that should reset the
   *  vault idle timer. Wired by main.tsx to vaultClient.activity(). */
  onActivity?: () => void
  /** Called when the active pane changes — the seam for chrome that must
   *  re-scope to the tab in front. The sidebar's ports view follows the
   *  active pane through this (nocx-wzc4.7); wired by main.tsx to a Solid
   *  signal.
   *
   *  It fires AFTER the pane's content has started, because the content is
   *  what answers "which machine/ports/origin is this". Chrome that follows
   *  the TAB and not its content — the panel (ADR-x7cvh8e1) — must not wait
   *  for a connection, so it uses `onActiveTabChange` below. */
  onActivePaneChange?: () => void
  onInspectStep?: (step: StepInspection) => void
  onStepSourceRemoved?: (elements: readonly HTMLElement[]) => void
  /** Called the moment a tab comes to the FRONT: `activePane` and the strip
   *  have moved, and `pane.start()` has not been awaited yet.
   *
   *  The panel belongs to the tab, and a person who switches to a tab that
   *  is still connecting is already in that tab: applying its panel here is
   *  what stops the previous tab's panel staying on screen (and a
   *  Ctrl/Cmd+B during the connect writing the old view onto the new tab).
   *  Wired by main.tsx. */
  onActiveTabChange?: () => void
  /** Listeners for `onPanesChanged` — see the method for why this is a
   *  subscription and not a single slot like the callbacks above. */
  private readonly paneSetListeners = new Set<() => void>()
  /** The snippet palette chord (⌥⌘P) was pressed in the active pane —
   *  forwarded from the pane's TerminalContent, whose terminal input and
   *  editor arbiter both land here. The composition root opens the
   *  palette (design §10.1). */
  onSnippetChord?: () => void
  /** The snippet library the completion provider in every pane reads, and
   *  the acceptance it delegates (design §10.2). Set once by the
   *  composition root; handed to each TerminalContent as it is built. */
  snippets?: SnippetProviderDeps
  onSnippetAccepted?: (snippetId: string) => void
  /** Where every pane reads "is what my session prints being written down"
   *  (nocx-22k1c.3). Set once by the composition root to the
   *  HistoryStatusStore, which owns the fact; a plain tab's card needs it to
   *  say what IS happening to its output beside what is not. Read through
   *  recordingSource() rather than handed to a pane directly, so a pane
   *  built before the root has wired it still sees the answer afterwards. */
  outputRecording?: OutputRecordingSource
  /** This window's one session-home source (nocx-9bpeq.13/.16) — set once
   *  by the composition root to the SAME instance the terminal-link
   *  opener uses, and handed to every pane's TerminalContent as it is
   *  built, so a session's home is opened through one binding no matter
   *  which of the two consumers asks first. */
  sessionHome?: SessionHomeSource
  /** Build a pane's own branch source (nocx-9bpeq.13 §3: "per pane" —
   *  never shared, unlike sessionHome above). Set once by the composition
   *  root to a factory bound to the git client's open/close; each pane
   *  calls it at most once, at construction, and owns disposing what it
   *  built. */
  createBranchSource?: () => BranchSource

  constructor(
    bar: HTMLElement,
    verticalHost: HTMLElement,
    panes: HTMLElement,
    client: WSClient,
    clipboard: ClipboardAccess,
    gate: ClipboardGate,
    banner: ClipboardBanner,
    profileClient: ProfileClient,
    tabStrip: TabStrip,
    layout: LayoutStore,
    uiState: UIStateClient,
  ) {
    this.panesContainer = panes
    this.client = client
    this.clipboard = clipboard
    this.gate = gate
    this.banner = banner
    this.profileClient = profileClient
    this.tabStrip = tabStrip
    this.bar = bar
    this.verticalHost = verticalHost
    this.layout = layout
    this.uiState = uiState

    // The wake diagnostic (wake-report.ts). It reads and never repairs, and
    // it exists because one half of the panes-lifecycle report — ssh panes
    // coming back EMPTY after a suspend, in the same process — was never
    // explained by the backend defect that explained the silence. The wake is
    // the one moment nobody could observe; this observes it.
    this.stopWakeReporter = startWakeReporter(() =>
      this.panes
        .map((pane) => pane.content.wakeObservation?.())
        .filter((o): o is WakeObservation => o !== undefined),
    )

    // Wire TabStrip intents.
    this.wireStrip(tabStrip)

    // ONE trigger for redrawing the strip: the cache changed. Every path that
    // asks the backend for something ends here rather than each one also
    // remembering to re-render — which is how two of them end up disagreeing
    // about what "after a close" looks like.
    this.subscriptions.push(this.layout.onChange(() => this.renderFromLayout()))

    // PANEL CHOICES WAITING FOR THEIR TAB'S ROW (see setActiveTabPanel). A
    // create's answer arrives as a layout change, and this is where a write
    // that had nowhere to go yet is sent. One subscription for the window's
    // lifetime; the map is empty except while a create is in flight.
    this.subscriptions.push(this.layout.onChange(() => this.flushPanelsAwaitingRow()))

    // A session this window was holding has been taken by another client
    // (nocx-oevq4, the nocx-server design D8). The pane is still on the strip
    // with its scrollback readable, and it is no longer connected to anything
    // — so the one thing that must not happen is silence, which leaves a
    // terminal that looks live and swallows every keystroke.
    const offSessionDisplaced = this.client.onSessionDisplaced((displaced) => {
      const name = this.sessionDisplayName(displaced.sessionId)
      showToast({
        level: 'warning',
        key: `session-lifecycle:${displaced.sessionId}`,
        message: name
          ? t(
              'app.displaced.named',
              '"{name}" is now open in another window — this one is no longer connected to it',
              { name },
            )
          : t(
              'app.displaced.unnamed',
              'A pane is now open in another window — this one is no longer connected to it',
            ),
      })
    })
    this.subscriptions.push(offSessionDisplaced)

    // A worker participant's tab has appeared (nocx-ui8q6.3): workers.spawn
    // minted it directly, with nobody's createTab in flight for this window
    // to learn it from, so this notification is the only way it is told
    // before its next layout.read.
    //
    // THE LIVE ENTRY GOES IN liveByPane BEFORE THE ROW REACHES THE CACHE,
    // and that order is the point: applyRemoteTab's own changed() fires
    // renderFromLayout synchronously, which — adopting being the ordinary
    // running state, exactly as it is for any row arriving mid-session —
    // calls adopt() on the new row in the SAME turn. adopt() asks
    // adoptionFor(row.id) exactly as it does for a row restored at boot, and
    // that answer only exists if the entry is already in the map before
    // adopt runs. Skipping this and letting the pane fall through to
    // adoptionFor's "nothing here" branch would open a SECOND local shell
    // over the participant's pane while the agent process the tab is
    // actually for keeps running with nobody attached — the exact class of
    // defect a soft degrade the UI contradicts (AGENTS.md).
    const offWorkerTabCreated = this.client.onWorkerTabCreated((fact) => {
      this.liveByPane.set(fact.firstPane.id, {
        sessionId: fact.sessionId,
        instanceId: fact.instanceId,
        sessionEpoch: fact.sessionEpoch,
        paneId: fact.firstPane.id,
        replayFrom: fact.replayFrom,
        attached: fact.attached,
      })
      this.layout.applyRemoteTab(fact.tab, fact.firstPane)
      // AND THEN ASK FOR THE STRIP, because the participant's tab did not
      // simply appear at the end of it (nocx-tdiqs). workers.spawn places the
      // tab IMMEDIATELY AFTER the coordinator's, and a placement in the
      // middle of a strip MOVES EVERY TAB AFTER IT one seat right: the
      // notification carries the one row that was minted, and the neighbours'
      // new positions are the backend's to state. So the row above is folded
      // in — the tab is on screen in the same turn rather than a round trip
      // later — and the order is then READ rather than derived, exactly as it
      // is after every other write that can move a neighbour. Deriving the
      // shift here instead would be a second owner of the strip's order, and
      // the two would disagree the first time the backend's rule changed.
      //
      // A FAILED READ IS NOT A FAILED TAB: readLayout reports it (its own
      // toast, its own layoutAvailable) and the window keeps the tab it
      // already drew, one seat to the right of where it belongs.
      void this.readLayout()
    })
    this.subscriptions.push(offWorkerTabCreated)

    // A worker participant's tab has LEFT the window (nocx-xn63t.4.6): a
    // coordinator called workers.close, the backend ended the participant's
    // session and took its tab out of the content store. This window is not
    // the caller and has no answer of its own to wait on, so this
    // notification is the only way it learns before its next layout.read —
    // and a window that is NOT told goes on drawing the tab, with nothing
    // behind its pane and the reconnect offer over it, which is the state the
    // owner was left looking at on 2026-09-17 until the window was reloaded.
    //
    // THE LIVE ENTRY GOES FIRST, the created fact's own ordering rule read
    // the other way: liveByPane is what adoptionFor consults, and an entry
    // left behind for a pane whose tab is gone would let a later render
    // reclaim a session the backend has already ended.
    const offWorkerTabClosed = this.client.onWorkerTabClosed((fact) => {
      for (const pane of this.layout.panesOf(fact.tabId)) this.liveByPane.delete(pane.id)
      this.layout.applyRemoteTabClosed(fact.tabId)
      // AND THEN ASK FOR THE STRIP, for the created fact's own reason: the
      // close renumbers the tabs that stayed (positions are dense 0..n-1), so
      // the order is READ rather than derived, exactly as it is after every
      // other write that can move a neighbour. A failed read is not a failed
      // close — readLayout reports it itself, and the tab is already off the
      // strip by the line above.
      void this.readLayout()
    })
    this.subscriptions.push(offWorkerTabClosed)

    window.addEventListener('keydown', this.onKeydown, true)
  }

  /** Return the mount host for the given strip based on orientation. */
  private hostFor(strip: TabStrip): HTMLElement {
    return strip.orientation === 'vertical' ? this.verticalHost : this.bar
  }

  /**
   * THE WINDOW IS GOING AWAY — stop everything this manager still holds.
   *
   * It is NOT `closePane`, and the difference is the whole method. Closing a
   * tab is a decision about one pane that the chain records, so it tells the
   * backend and asks for the replacement. A window going away decides
   * nothing: the sessions outlive it (design §1), so a teardown that sent
   * `panes.close` would end work the person never closed. The panes are
   * merely let go.
   *
   * What it must do is stop every deferred thing that could still run, and
   * it does that through the owner that already cancels it rather than by
   * growing a second teardown: `Pane.close` cancels the work-finished window,
   * aborts the mount, drops the viewport observer and disposes the content,
   * which is where the settle backstop and the opening card live. The strip
   * releases its Solid root. The rest is this class's own listeners.
   *
   * Without it a test file that mounts a manager per case leaves a live pane
   * per case behind, and the content's three-second settle backstop fires
   * after the jsdom environment has gone: the strip's Solid computation then
   * inserts into a `document` that no longer exists, which is the
   * `ReferenceError` nocx-gd87c was filed for.
   */
  dispose(): void {
    if (this._disposed) return
    this._disposed = true
    window.removeEventListener('keydown', this.onKeydown, true)
    if (this.notReconnectedScheduled !== null) {
      clearTimeout(this.notReconnectedScheduled)
      this.notReconnectedScheduled = null
    }
    this.notReconnected.clear()
    for (const unsubscribe of this.subscriptions) unsubscribe()
    this.subscriptions.length = 0
    this.displayRevisionListeners.clear()
    this.paneSetListeners.clear()
    this.helperInventoryListeners.clear()
    this.stopWakeReporter()
    for (const pane of this.panes) {
      pane.close()
      pane.pane.remove()
    }
    this.panes.length = 0
    this.activePane = null
    this.pendingDuplicateRows.clear()
    this.pendingDuplicateActivation = null
    this.tabStrip.unmount()
  }

  get paneCount(): number {
    return this.panes.length
  }
  /** Subscribe to changes in pane display state, such as title or decoration. */
  onDisplayRevision(listener: () => void): () => void {
    this.displayRevisionListeners.add(listener)
    return () => this.displayRevisionListeners.delete(listener)
  }

  get initialPaneReady(): Promise<void> {
    if (!this._initialPaneReady) {
      throw new Error('initialPaneReady accessed before openInitialPane')
    }
    return this._initialPaneReady
  }

  /** Mount the tab strip and open the initial terminal pane.
   *
   *  Callable exactly once, and that is enforced here rather than documented:
   *  a second call would mount the strip again and open a second "initial"
   *  pane. This epic has already removed one contract that held by coincidence
   *  (mount-once, which lived in a private flag inside one PaneContent
   *  implementation instead of at the seam), so a comment is not enough.
   *
   *  `initialPaneReady` resolves only from terminal content — a non-terminal
   *  first tab must not be able to report the app healthy. */
  openInitialPane(initialPanel?: TabPanel): Promise<void> {
    if (this._initialPaneReady) {
      throw new Error('openInitialPane called twice; the composition root calls it exactly once')
    }
    // The promise is assigned SYNCHRONOUSLY even though the work is not: the
    // composition root reads `initialPaneReady` in the same turn it calls
    // this, and that contract predates the read this now waits on.
    this._initialPaneReady = this.boot(initialPanel)
    return this._initialPaneReady
  }

  /**
   * Mount the strip, read the layout, and put on screen whatever the backend
   * says is there — or open one pane when it says nothing is.
   *
   * THE READ COMES FIRST, and that ordering is the bead: a renderer that
   * opened a pane and then asked would have decided what the window looks
   * like before finding out. Reloading with the backend still up therefore
   * brings back the tabs with their colours, names, order and pinning,
   * because none of it was ever here.
   *
   * WHETHER THE SHELL COMES BACK IS NOT THE RENDERER'S TO DECIDE any more.
   * The backend is a process of its own that outlives this window (design
   * §1), so `sessions.live` is asked first (primeLiveSessions): a pane the
   * coordinator is still running is TAKEN BACK, with the output produced
   * while nothing was attached, and a pane it holds nothing for starts a
   * fresh session in its place exactly as it always did. The same split
   * applies to an ssh pane — a connection still held is reclaimed, and one
   * that is gone is made again, which is not a resurrection and never looks
   * like one.
   */
  private async boot(initialPanel?: TabPanel): Promise<void> {
    this.tabStrip.mount(this.hostFor(this.tabStrip))
    // THE WINDOW CAN GO AWAY WHILE THIS IS STILL ASKING. Every `await` below
    // is a round trip, and the manager may be disposed inside it — the
    // composition root tears the window down on a reload, and a test disposes
    // one before an answer it deliberately held. So each step that RESUMES
    // the start asks whether there is still a window to resume it for. A
    // boot that went on would create the first pane, write its tab through
    // `layout.openTab` and start a terminal in a window nothing can show:
    // work with no owner, and one more timer armed past teardown (nocx-gd87c).
    if (this._disposed) return
    // A CLEAN START, when the person asked for one (nocx-yejir). The chain is
    // still READ — a tab opened in this session must be recorded, or the
    // commands run in it have no pane to anchor their blocks to — and any row
    // that arrives on it does not become a pane.
    //
    // THE LEFTOVERS WERE ALREADY MARKED CLOSED, by the backend, before this
    // renderer could ask for anything (app.clearWindowOnCleanStart,
    // nocx-l21ib.4): a backend start IS an application start, so the decision
    // belongs there, in one transaction, rather than as a close per tab from
    // here. So on the ordinary clean start this read returns nothing, and
    // what the skip below still covers is the case the sweep cannot see — a
    // renderer reloading against a backend that is already up, whose chain
    // holds the tabs THIS session opened.
    //
    // Marked, not deleted: the rows stay, with every block still anchored to
    // the pane that printed it. Deleting the chain would null those anchors
    // (entries.pane_id ON DELETE SET NULL), a quieter and much larger loss
    // than the one that was asked for.
    if (!restoreOnStartup()) {
      await this.readLayoutWithoutAdopting()
      if (this._disposed) return
      const fresh = this.createInitialPane(initialPanel)
      await this.activate(fresh)
      if (this._disposed) return
      const content = fresh.content
      if (!(content instanceof TerminalContent)) throw new Error('initial pane is not a terminal')
      const ready = await content.ready
      if (this._disposed) return
      if (!ready) throw new Error('initial pane failed to start')
      return
    }
    // THE SAVED CONNECTIONS AND THE LIVE SESSIONS BEFORE THE CHAIN, because
    // adoption reads both and adoption happens inside the read (see
    // savedProfiles, liveByPane). Together, not in sequence: neither answer
    // depends on the other, and a restore should not wait for two round trips
    // where one will do.
    await Promise.all([this.primeProfiles(), this.primeLiveSessions()])
    if (this._disposed) return
    await this.readLayout()
    if (this._disposed) return
    // readLayout's change notification has already adopted whatever the
    // backend holds; an empty chain means a first pane to open.
    // ONE ACTIVATION, DECIDED HERE. Adoption puts every stored row on screen
    // and activates none of them (`adopt`), so the window's answer to "which
    // tab is in front" is made once rather than falling out of whichever row
    // the chain handed over last.
    //
    // The answer is the tab the person LEFT, which the UI-state document
    // holds (nocx-mqie.4): the mirror was filled by the composition root's
    // `load()` before this manager was built, so it is readable here without
    // a second round trip and without boot waiting on one.
    //
    // A remembered id matching no pane falls through to the first one. That
    // is not a defect to fix later: the tab SET is not restored yet
    // (nocx-l21ib), so a pane a person had in front can legitimately be gone
    // by the next launch, and the window still has to open on something.
    const remembered = this.uiState.state.activeTab
    const front =
      this.panes.find((p) => p.wireId === remembered) ??
      this.panes[0] ??
      this.createInitialPane(initialPanel)
    const tabId = this.tabIdOfPane(front)
    const tab = tabId ? this.layout.tab(tabId) : undefined
    // Empty/expanded is an unchosen row (including a backend replacement).
    // Empty/collapsed is an explicit no-panel choice and must survive boot.
    if (initialPanel && tab?.panelView === '' && !tab.panelCollapsed) {
      this.setPanePanel(front, initialPanel)
    }
    const content = front.content
    if (!(content instanceof TerminalContent)) {
      // `initialPaneReady` is what reports the app healthy, so it may only
      // ever resolve from terminal content.
      throw new Error('initial pane is not a terminal')
    }
    const activation = this.activate(front)
    // A RESTORED CONNECTION IS NOT WHAT "the application started" MEANS, and
    // the window must not wait on one. Its session is a round trip to another
    // machine: it can be refused by a host that is down, or take a minute to
    // say so, and either would be read here as the application having failed
    // to start — `initialPaneReady` is what reports the app healthy. What did
    // or did not happen to the connection is the pane's own to report
    // (watchReconnect), and it reports it whether anybody was in front of it
    // or not.
    if (this.layout.panes().find((row) => row.id === front.wireId)?.kind === 'ssh') {
      void activation
      return
    }
    await activation
    if (this._disposed) return
    const ok = await content.ready
    // A start that FAILED in a window that is already gone is not a start
    // that failed: `initialPaneReady` reports the application's health, and
    // there is no application left to report on.
    if (this._disposed) return
    if (!ok) throw new Error('initial pane failed to start')
  }

  /**
   * Read the chain for a CLEAN START: learn what is there, show none of it.
   *
   * The read still happens, because the chain is where a tab opened in this
   * session is recorded — without it this session's commands would anchor
   * their blocks to nothing — and because the store learns the default
   * workspace a new tab belongs in. What the setting removes is the window
   * opening on what was left, and that is done by naming those rows rather
   * than by not reading them.
   *
   * On a cold start the chain is empty by the time this runs: the backend
   * marked the leftovers closed and no window read returns a closed row.
   * What is left for this to name is the RELOAD — the same backend, still
   * holding the rows this session opened, which no sweep at startup could
   * have seen.
   */
  private async readLayoutWithoutAdopting(): Promise<void> {
    // ADOPTION IS SUPPRESSED FOR THE LENGTH OF THE READ, rather than undone
    // after it. The rows arrive on the read's own change notification, so a
    // manager that adopted them and dropped the chrome afterwards would have
    // opened every one of them for the length of a turn — and now that an
    // ssh row reconnects on adoption (nocx-9y4ku), that turn is a connection
    // to every stored host, and a vault unlock behind it, on the one startup
    // that was asked to open nothing.
    this.adopting = false
    try {
      await this.readLayout()
    } finally {
      this.adopting = true
    }
    // Named AFTER the read, because that is when the rows are known. From
    // here on the ordinary skip in renderFromLayout keeps them off screen.
    for (const row of this.layout.panes()) this.notShown.add(row.id)
  }

  /**
   * Read the saved connections, once, for the reconnects a restore is about
   * to make (see savedProfiles).
   *
   * FAIL-QUIET, and the degrade is real rather than nominal: with no
   * profiles in hand a stored endpoint is still reopened, through
   * ~/.ssh/config and the host it names, which is how a pane opened on a
   * bare host or an alias was opened in the first place. What is lost is a
   * saved connection's port and auth bindings, and the connection that then
   * fails says so through the same path any failed reconnect does.
   */
  private async primeProfiles(): Promise<void> {
    try {
      this.savedProfiles = await this.profileClient.listProfiles()
    } catch (err) {
      this.savedProfiles = []
      log.warn('nocx: the saved connections could not be read before a restore', {
        error: err instanceof Error ? err.message : String(err),
      })
    }
  }

  /**
   * Ask the coordinator what it is still running, once, before the chain is
   * drawn (design D5, §5).
   *
   * This is the half of a reclaim the renderer cannot supply. `sessions.live`
   * names, per live session, the pane it is the pipe of and the offset a
   * fresh client attaches at; `adoptionFor` turns one of those into the claim
   * a pane makes instead of an open.
   *
   * FAIL-QUIET, but NOT answered with a fresh shell (nocx-3an1s.1.5). A
   * failed read is recorded as a failure rather than left as an empty map:
   * `adoptionFor` then gives every restored pane a claim that asks again at
   * mount, and when the answer is still a failure the pane keeps its surface
   * and its card instead of opening a second shell over a live one. The
   * degrade is visible — the card says no shell was started — and it is not
   * contradicted anywhere in the UI.
   *
   * Sessions with no pane are skipped rather than guessed at: a session that
   * is the pipe of no recorded pane is a legitimate state (the schema says
   * so), and attaching one to whichever row came back first would put a
   * stranger's output into somebody's tab.
   */
  private async primeLiveSessions(): Promise<void> {
    this.liveInventoryUnavailable = false
    try {
      this.absorbLiveSessions(await this.readLiveSessions())
    } catch (err) {
      this.liveInventoryUnavailable = true
      log.warn('nocx: the coordinator could not say what it is still running', {
        error: err instanceof Error ? err.message : String(err),
      })
    }
    log.info('nocx: live sessions the coordinator is holding', { panes: this.liveByPane.size })
  }

  private readLiveSessions(): Promise<LiveSession[]> {
    return this.client.listLiveSessions((recovery) => {
      this.helperUpdateRecovery = recovery ?? {}
    })
  }

  /** One inventory answer becomes the adoption map. */
  private absorbLiveSessions(sessions: readonly LiveSession[]): void {
    this.liveByPane.clear()
    for (const entry of sessions) {
      if (entry.paneId === null) continue
      this.liveByPane.set(entry.paneId, entry)
    }
  }

  /** Ask again, once, for every pane whose first answer was a failure.
   *
   *  Returns whether the backend answered. The caller decides what an
   *  unanswered question means for its pane, and the answer is shared so a
   *  restore of ten panes costs one read rather than ten. */
  private refreshLiveInventory(): Promise<boolean> {
    if (this.liveInventoryRefresh !== null) return this.liveInventoryRefresh
    const refresh = this.readLiveSessions().then(
      (sessions) => {
        this.absorbLiveSessions(sessions)
        this.liveInventoryUnavailable = false
        return true
      },
      (err: unknown) => {
        this.liveInventoryUnavailable = true
        log.warn('nocx: the coordinator still cannot say what it is running', {
          error: err instanceof Error ? err.message : String(err),
        })
        return false
      },
    )
    const tracked = refresh.finally(() => {
      if (this.liveInventoryRefresh === tracked) this.liveInventoryRefresh = null
    })
    this.liveInventoryRefresh = tracked
    return tracked
  }

  /**
   * Refresh the helper-owned observation cache for the overview.
   *
   * The read is deliberately open-time capable: `OverviewPort.snapshot()` is
   * synchronous, so the response updates the cache and notifies an already
   * mounted overview instead of making the surface guess or await inside
   * rendering.
   */
  refreshHelperSessions(): Promise<void> {
    if (this.helperInventoryRequest !== null) return this.helperInventoryRequest
    this.helperSessions.clear()

    const request = this.client
      .listHelperSessions()
      .then((entries) => {
        this.helperSessions.clear()
        for (const entry of entries) {
          this.helperSessions.set(entry.hostSessionId.session, entry)
        }
        for (const listener of this.helperInventoryListeners) listener()
      })
      .catch((err: unknown) => {
        this.helperSessions.clear()
        log.warn('nocx: helper session observations are unavailable', {
          error: err instanceof Error ? err.message : String(err),
        })
        for (const listener of this.helperInventoryListeners) listener()
      })
      .finally(() => {
        this.helperInventoryRequest = null
      })
    this.helperInventoryRequest = request
    return request
  }

  /**
   * The helper's observation of the pane's session, or null when no helper
   * answered for it.
   *
   * ONE JOIN, used by every projection below it. AD-7 as amended makes the
   * execution host mint the session identity, so the coordinator's session id
   * IS the helper's `hostSessionId.session` and the lookup is a lookup rather
   * than a type confusion — establishing which cost nocx-k6p18.13 a wrong
   * turn. A second copy of it here would be a second place for that to be
   * re-derived wrongly.
   */
  private helperObservationFor(
    content: PaneContent | undefined,
  ): NonNullable<SessionEntry['observed']> | null {
    const origin = content?.activeOrigin?.() ?? null
    const sessionId = origin?.kind === 'ssh' ? origin.sessionId : content?.lineage?.()?.sessionId
    if (!sessionId) return null
    return this.helperSessions.get(sessionId)?.observed ?? null
  }

  private cwdObservationFor(content: PaneContent | undefined): CwdObservation {
    const origin = content?.activeOrigin?.() ?? null
    if (origin?.kind === 'local') {
      if (origin.cwdVerified && origin.cwd !== null && origin.cwd.trim() !== '') {
        return { state: 'known', cwd: origin.cwd }
      }
      return { state: 'unobserved' }
    }

    const observed = this.helperObservationFor(content)
    if (observed === null) return { state: 'unobserved' }
    const observedCwd = observed.cwd
    if (
      observed.unavailable.includes('cwd') ||
      observedCwd === undefined ||
      observedCwd.trim() === ''
    ) {
      return { state: 'unavailable' }
    }
    return { state: 'known', cwd: observedCwd }
  }

  /**
   * The helper's three derived process diagnostics (nocx-k6p18.12), each
   * judged on its own.
   *
   * `unavailable` is consulted per FIELD and before the value, which is the
   * only order that works: the helper may name a diagnostic unavailable and
   * still carry a value for it — a start time from an earlier answer, a
   * parent that has since changed — and a reader that looked at the value
   * first would show it. That is the same defect the cwd projection above
   * exists to prevent, in three more places.
   *
   * There is no local-session branch. These facts come from the helper's
   * inspector and nothing on this machine produces them, so a local pane's
   * answer is honestly "nobody could be asked" rather than a value assembled
   * out of what the renderer happens to know.
   */
  private processObservationFor(content: PaneContent | undefined): ProcessObservation {
    const observed = this.helperObservationFor(content)
    if (observed === null) return { observed: false }

    const unavailable = (name: 'startTime' | 'ppid' | 'state'): boolean =>
      observed.unavailable.includes(name)

    let startTimeMs: number | null = null
    if (!unavailable('startTime') && observed.startTime !== undefined) {
      const parsed = Date.parse(observed.startTime)
      // An instant that does not parse is not an instant. NaN would flow into
      // an age and print as a duration, which is a value invented at the last
      // possible moment.
      if (Number.isFinite(parsed)) startTimeMs = parsed
    }
    // Zero is not a parent any session the helper spawned can have, so it is
    // the same absence the wire's omission is rather than a second state.
    const ppid =
      unavailable('ppid') || observed.ppid === undefined || observed.ppid <= 0
        ? null
        : observed.ppid
    const processState =
      unavailable('state') || observed.state === undefined ? null : observed.state

    return { observed: true, processState, startTimeMs, ppid }
  }

  /**
   * The claim a restored pane makes instead of an open, or undefined when the
   * coordinator answered that it holds nothing for it.
   *
   * THE ENTRY IS TAKEN OUT OF THE MAP HERE, at build time, not inside the
   * thunk: two panes must not be handed the same session even if only one of
   * them is ever shown. The thunk itself runs at mount (TerminalContent's
   * adoptSession), which is where the claim actually takes the session off
   * whoever holds it — a pane built during a restore and closed before it was
   * ever displayed claims nothing.
   *
   * THREE ANSWERS, AND THE THIRD IS THE FIX (nocx-3an1s.1.5):
   *
   *  - an entry was listed → claim it, and keep it if the claim is uncertain;
   *  - the inventory ANSWERED and names no entry → proven absence, so the
   *    pane opens a fresh session exactly as it always did;
   *  - the inventory FAILED → a claim that asks again, and then either
   *    reclaims the same session or throws LiveSessionUncertainError. The
   *    pane never opens a replacement on a question nobody answered.
   */
  private adoptionFor(paneId: string): (() => Promise<SessionHandle | null>) | undefined {
    if (this.liveInventoryUnavailable) {
      return () => this.recoverLiveSession(paneId)
    }
    const entry = this.liveByPane.get(paneId)
    if (entry === undefined) {
      if (this.helperUpdateRecovery[paneId] === undefined) return undefined
      let retry = false
      return () => {
        const claim = this.recoverHelperUpdate(paneId, retry)
        retry = true
        return claim
      }
    }
    this.liveByPane.delete(paneId)
    return () => this.reclaimLiveSession(paneId, entry)
  }

  /** Ask the unanswered inventory question again for one pane, then take its
   *  session back — or refuse to decide.
   *
   *  `null` is reserved for an ANSWERED inventory that names nothing: that is
   *  proof the coordinator holds no shell for this pane, and a fresh one is
   *  the honest recovery. A failed read is not proof, and it throws instead. */
  private async recoverLiveSession(paneId: string): Promise<SessionHandle | null> {
    if (this.liveInventoryUnavailable) {
      const answered = await this.refreshLiveInventory()
      if (!answered) {
        throw new LiveSessionUncertainError(
          'The coordinator could not say whether this tab\u2019s session is still running. No new shell was started.',
        )
      }
    }
    const entry = this.liveByPane.get(paneId)
    if (entry === undefined) return this.recoverHelperUpdate(paneId, true)
    this.liveByPane.delete(paneId)
    return this.reclaimLiveSession(paneId, entry)
  }

  private async recoverHelperUpdate(paneId: string, retry: boolean): Promise<SessionHandle | null> {
    if (retry && this.helperUpdateRecovery[paneId]?.status === 'pending') {
      try {
        const sessions = await this.client.listLiveSessions((recovery) => {
          const current = recovery?.[paneId]
          if (current === undefined) delete this.helperUpdateRecovery[paneId]
          else this.helperUpdateRecovery[paneId] = current
        }, paneId)
        const live = sessions.find((entry) => entry.paneId === paneId)
        if (live !== undefined) return this.reclaimLiveSession(paneId, live)
      } catch (err) {
        log.warn('nocx: helper update recovery retry failed', {
          error: err instanceof Error ? err.message : String(err),
        })
      }
    }
    const recovery = this.helperUpdateRecovery[paneId]
    if (recovery?.status === 'pending') {
      throw new LiveSessionUncertainError(
        t(
          'app.restore.helperUpdatePending',
          'Could not confirm that the terminal session ended during the application update.',
        ),
      )
    }
    if (recovery?.status === 'ended') {
      delete this.helperUpdateRecovery[paneId]
      showToast({
        level: 'warning',
        message: t('app.restore.helperUpdateEnded', 'Session ended due to application update'),
        // ONE SESSION, ONE LIFECYCLE NOTICE (nocx-aua3h): a restoration that
        // reports the same session twice replaces its own line instead of
        // stacking a second one about the same end.
        key: `session-lifecycle:${recovery.sessionId}`,
      })
      void this.client.acknowledgeHelperUpdate(recovery.sessionId).catch((err: unknown) => {
        log.warn('nocx: could not acknowledge helper update recovery', {
          error: err instanceof Error ? err.message : String(err),
        })
      })
    }
    return null
  }

  /** Claim one listed session, or say what the failure was.
   *
   *  A CLAIM THAT FAILED WITHOUT A VERDICT KEEPS THE ENTRY (nocx-3an1s.1.5):
   *  the retry must find the same session again, and the pane must not open a
   *  replacement over a shell that may still be running. Only the backend's
   *  own `unknown-session` is a verdict, and only then does this answer null
   *  and let the pane open a fresh shell — saying so out loud, because a
   *  person who left a command running has to be told what came back is not
   *  it. */
  private async reclaimLiveSession(
    paneId: string,
    entry: LiveSession,
  ): Promise<SessionHandle | null> {
    try {
      const handle = await this.client.reclaimSession(entry)
      this.liveByPane.delete(paneId)
      return handle
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      if (isProvenSessionAbsence(err)) {
        log.info('nocx: the session a restored pane was the pipe of has ended', {
          pane: paneId,
          error: message,
        })
        showToast({
          level: 'warning',
          message: t(
            'app.restore.sessionEnded',
            'The session this tab was running has ended ({error}) — a new shell was started',
            { error: message },
          ),
          key: `session-lifecycle:${entry.sessionId}`,
        })
        return null
      }
      this.liveByPane.set(paneId, entry)
      log.warn('nocx: a live session could not be reclaimed, and its shell is not proven gone', {
        pane: paneId,
        error: message,
      })
      throw new LiveSessionUncertainError(
        `The session this tab was running could not be checked (${message}). No new shell was started.`,
      )
    }
  }

  /** Read the chain, and say so in the product when it cannot be read. */
  private async readLayout(): Promise<void> {
    // Set BEFORE the read, because the read's own change notification is
    // what puts the restored panes on screen: a flag set afterwards would
    // make the first — and most important — redraw the one that is skipped.
    this.layoutAvailable = true
    try {
      await this.layout.load()
    } catch (err) {
      this.layoutAvailable = false
      const message = err instanceof Error ? err.message : String(err)
      log.warn('nocx: the layout store is unavailable', { error: message })
      showToast({
        level: 'warning',
        message: t(
          'tabs.notRemembered',
          'Tabs are not being remembered — the layout store is unavailable',
        ),
      })
    }
  }
  // ── Tab creation ──────────────────────────────────────────────────────

  /**
   * The tab a pane is in, as far as this window can know it: the chain's
   * answer when the chain has answered, and otherwise the tab this window
   * minted for that pane a moment ago and is still waiting to hear about.
   *
   * THE ORDER IS DELIBERATE. The cache is asked first because it is the
   * backend's own account and a pane can be moved between tabs (panes.move);
   * the renderer's note is only ever a STAND-IN for a create still in flight.
   */
  private tabIdOfPane(pane: Pane): string | undefined {
    return this.layout.tabOf(pane.wireId)?.id ?? this.tabIdOfCreatedPane.get(pane.wireId)
  }

  /**
   * The pane's one identity, and the row that goes with it.
   *
   * The id is minted HERE and the object is created THERE, which is §7's
   * split: a pane id is durable, so it cannot come from a backend instance,
   * and the row is the backend's to write. The chrome is built in the same
   * turn the user pressed the key; a refusal arrives on `created`, and a pane
   * the backend refused must not stay on screen.
   *
   * With no layout store the id is still a UUIDv7 and still one identity for
   * lifecycle history and secrets.paneClosed — it is simply not stored.
   *
   * THE READINESS COMES BACK WITH THE ID because the session may not name a
   * pane before its row exists: `open` refuses a paneId it cannot resolve
   * (-32602, nocx-isoph.2) and that refusal is deliberate, so a session
   * racing its own pane row would be refused outright and leave a tab that
   * never appears (nocx-rtg0.29). Returning the id alone is what made that
   * race impossible to close at the call site.
   */
  private mintPane(
    kind: 'local' | 'ssh',
    endpoint: string | null,
    /** Where this tab goes, when the answer is not "beside whichever tab is
     *  in front, in the workspace the window shows" — which is the ordinary
     *  case and the only one a create had before nocx-ouru5.1.4's Duplicate
     *  asked for a tab beside a row the person POINTED AT. */
    seat?: TabSeat,
    /** Where an ssh pane was opened from — the saved connection and the route —
     *  stored on the row so a restore binds by it instead of matching the
     *  endpoint string (nocx-oalo1.9.2). Absent for a local pane, and absent
     *  for an ssh pane whose opener knows no route. */
    route?: PaneRoute,
  ): PaneIdentity {
    // No store is a DEGRADE, not a refusal: the id is minted and simply
    // names no row, which `registered: false` states rather than leaving the
    // caller to infer it from a promise that never settles.
    if (!this.layoutAvailable) return { paneId: uuidv7(), registered: Promise.resolve(false) }
    // Into the workspace the window is SHOWING, not into the default: the
    // strip draws one workspace's tabs, so a tab that opened somewhere else
    // would either vanish on arrival or drag the window away from where the
    // person was working. The default is where it goes when that is where
    // they are.
    const opened = this.layout.openTab(
      // THE ROW'S cwd is where the shell is asked to start, and empty is the
      // ordinary answer: a tab the person opened has no directory yet — the
      // shell reports one a round trip later. A duplicate KNOWS the
      // directory (it is the source pane's own verified report), so it says
      // so here, which is also what lets the new shell start there.
      { kind, endpoint, cwd: seat?.cwd ?? '', route },
      seat?.workspaceId ?? this.currentWorkspaceId(),
      seat?.afterTabId ?? (this.activePane ? this.tabIdOfPane(this.activePane) : undefined),
    )
    // WHAT THIS CREATE ASKED FOR, recorded before the answer exists: the seat
    // of the NEXT create is this tab, and a create asked for in the same turn
    // — a second Cmd+T before the first answer arrives — has no row in the
    // cache to name it by (nocx-ouru5.1.3).
    this.tabIdOfCreatedPane.set(opened.paneId, opened.tabId)
    if (seat) this.pendingDuplicateRows.add(opened.paneId)
    // ONE handler with both arms, not a .then() and a .catch(): two handlers
    // on the same promise leave the first one's rejection unhandled, which
    // surfaces as a process-level unhandled rejection rather than as the
    // toast below.
    //
    // Its BOOLEAN is the pane's readiness, so the two answers the session
    // needs — "there is a row" and "there is not, for either reason" — come
    // off the one handler that already knew them.
    const registered = opened.created.then(
      () => {
        this.registered.add(opened.paneId)
        // The chain has the row now, so the renderer's own note of "the tab I
        // asked for" has done its job and must not outlive it: a pane can be
        // MOVED to another tab (panes.move), and a stale answer here would
        // outvote the chain's.
        this.tabIdOfCreatedPane.delete(opened.paneId)
        // AND THEN ASK FOR THE STRIP, because a create seats the tab beside
        // its anchor by RENUMBERING the strip, and its answer carries only
        // the row it minted (nocx-ouru5.1.3). The neighbours' new positions
        // are the backend's to state, so the order is READ rather than
        // derived — the same rule the worker's own tab follows when it
        // arrives over workers.tabCreated.
        //
        // Folding the one row and sorting by the positions the cache still
        // holds compared the new tab's fresh position with a neighbour's
        // stale one; the tie broke by array order, and with the first of five
        // tabs active the new tab landed third instead of second.
        //
        // The session starts on the create's answer. A duplicate's strip
        // row waits for the read so its first position uses the same
        // snapshot as its neighbours. On read failure, keep the pane
        // reachable in the last available order and let readLayout report it.
        void this.readLayout().then(() => {
          if (!this.pendingDuplicateRows.delete(opened.paneId)) return
          this.tabStrip.reorder(this.stripRows())
          const activation = this.pendingDuplicateActivation
          if (activation?.pane.wireId === opened.paneId) {
            void this.activateVisiblePane(activation.pane, activation.started)
          }
        })
        return true
      },
      (err: unknown) => {
        this.tabIdOfCreatedPane.delete(opened.paneId)
        this.pendingDuplicateRows.delete(opened.paneId)
        this.unconfirmedPanels.delete(opened.tabId)
        this.panelsAwaitingRow.delete(opened.tabId)
        const message = err instanceof Error ? err.message : String(err)
        log.error('nocx: the backend refused a new tab', { error: message })
        showToast({
          level: 'danger',
          message: t('panes.openTab.failed', 'Could not open a tab: {message}', { message }),
        })
        const orphan = this.panes.find((p) => p.wireId === opened.paneId)
        if (orphan) this.dropChrome(orphan)
        return false
      },
    )
    return { paneId: opened.paneId, registered, startCwd: seat?.cwd }
  }

  /** The panes' view of the recording fact, resolved at READ time rather
   *  than captured at pane construction (nocx-22k1c.3).
   *
   *  Late binding on purpose: a restore builds panes from the layout chain
   *  well after the composition root has run, but nothing guarantees the two
   *  orders, and a pane handed `undefined` once would go on saying nothing
   *  about its output for the life of the tab. Resolving per call costs one
   *  indirection and cannot go stale. */
  private recordingSource(): OutputRecordingSource {
    return {
      outputRecording: () => this.outputRecording?.outputRecording() ?? 'unknown',
      subscribe: (listener) => this.outputRecording?.subscribe(listener) ?? (() => {}),
    }
  }

  /** A fresh startup tab receives the supplied default before activation. */
  private createInitialPane(panel?: TabPanel): Pane {
    const pane = this.buildLocalPane(this.mintPane('local', null), false)
    if (panel) this.setPanePanel(pane, panel)
    return pane
  }

  /** Create a new local terminal pane and activate it: mint the identity,
   *  ask the backend for the tab, and put the chrome up in the same turn. */
  newPane(): Pane {
    return this.buildLocalPane(this.mintPane('local', null))
  }

  /** The chrome and content of a LOCAL terminal pane with a given identity —
   *  one implementation for a pane the user just asked for and a pane the
   *  chain already holds, because "a local pane" must not mean two things. */
  private buildLocalPane(
    identity: PaneIdentity,
    activateNow = true,
    /** The live session the coordinator holds for this pane, as the claim
     *  that takes it back (adoptionFor). Undefined for a pane the user just
     *  asked for — there is nothing running to take. */
    adoptSession?: () => Promise<SessionHandle | null>,
  ): Pane {
    const paneRef = { current: undefined as Pane | undefined }
    const content = new TerminalContent(
      this.client,
      identity,
      this.clipboard,
      this.gate,
      this.banner,
      this.profileClient,
      (tooltip) => paneRef.current?.updateTooltip(tooltip),
      // The alt-screen callback that used to sit here is gone with the
      // parameter. It toggled `#app.alt-screen`, which emptied the tab strip so
      // a viewport-sized fullscreen terminal grid would not paint through it; the
      // fullscreen region lives inside its pane now (nocx-6w4z).
      undefined,
      {
        onSubtitleChange: (subtitle) => paneRef.current?.updateSubtitle(subtitle),
        // A tool call in an answer names the session it touched by the
        // pane's own name (nocx-vnzek). Only this manager can answer it —
        // the session may be another pane's.
        sessionName: (id) => this.sessionDisplayName(id),
        adoptSession,
        onWarningChange: (warning, label) => paneRef.current?.setWarningState(warning, label),
        onRemoteChange: (remote) => paneRef.current?.updateRemote(remote),
        outputRecording: this.recordingSource(),
        sessionHome: this.sessionHome,
        createBranchSource: this.createBranchSource,
        onPortsTargetChange: () => this.onActivePaneChange?.(),
        onInspectStep: this.onInspectStep,
        onStepSourceRemoved: this.onStepSourceRemoved,
        onActiveOriginChange: () => this.onActivePaneChange?.(),
        onSetupVault: this.onSetupVault,
        onCreateSecret: this.onCreateSecret,
        onSnippetChord: this.onSnippetChord,
        snippets: this.snippets,
        onSnippetAccepted: this.onSnippetAccepted,
        onOpenAgentSettings: this.onOpenAgentSettings,
        onManagePermissions: this.onManagePermissions,
        onOpenHostSettings: this.onOpenHostSettings,
        onProgramTitleChange: (programTitle) => paneRef.current?.updateProgramTitle(programTitle),
        onPaneObservationChange: (state, children) =>
          paneRef.current?.updatePaneObservation(state, children),
        onConnectionConditionChange: (condition) =>
          paneRef.current?.updateConnectionCondition(condition),
        // Where the pane IS, recorded so a restart reopens it there
        // (nocx-zkiv4). Fire-and-forget and fail-quiet: a directory the
        // chain did not take costs the NEXT restore its cwd — it falls back
        // to the one the pane was created in — and never costs the pane the
        // person is working in now.
        onPaneCwdChange: (cwd) => {
          if (!this.layoutAvailable) return
          void this.layout.setPaneCwd(identity.paneId, cwd).catch((err: unknown) => {
            log.warn('nocx: the pane cwd was not recorded', {
              error: err instanceof Error ? err.message : String(err),
            })
          })
        },
      },
    )
    const descriptor: ContentDescriptor = {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      // No placeholder. A terminal pane is named after where it is, and that
      // arrives one WebSocket round-trip after the pane appears; printing
      // 'Terminal' in the meantime showed a word that is never the answer and
      // then replaced it, which reads as a flicker rather than as loading
      // (nocx-83a). An empty title is honest and the strip's width is fixed, so
      // nothing moves when the real one lands.
      defaultTitle: '',
    }
    const pane = this.addPane(content, descriptor, identity.paneId, activateNow)
    paneRef.current = pane
    return pane
  }

  /** Open a connection the user just asked for: mint the identity, ask the
   *  backend for the tab, and put the chrome up in the same turn.
   *
   *  `name` is the saved connection's own display name, when the row that
   *  opened this pane has one (nocx-ouru5.1.2): the tab and the composer say
   *  "Production · dev@host" instead of the bare address. Absent for a
   *  hand-typed host and for a connection nobody named — both keep the host
   *  alone, which is what they had. */
  newSSHPane(
    profileId: string,
    host: string,
    user?: string,
    port?: number,
    name?: string,
    aliasSnapshot?: AliasSnapshot,
  ): Pane {
    log.info('nocx: newSSHPane called', { profileId, host, user, port, name })
    // The endpoint is the destination the pane applies at, which is what §5
    // stores — and what a restore reconnects through. The route is stored
    // BESIDE it, because a restore binds by the saved connection's id rather
    // than by re-deriving one from this string (nocx-oalo1.9.2, carrying
    // nocx-yrgxc).
    //
    // A DIRECT-HOST row is written with the `ssh://` prefix (nocx-u0yy1): it
    // is what keeps "the person chose no port" apart from the synthetic `:22`
    // an older row carries for every destination, so a restore can send 22
    // only when 22 was actually named. A saved profile keeps its own endpoint
    // — `user@host:port`, port 22 when the profile names none.
    const identity = this.mintPane(
      'ssh',
      endpointOf(host, user, port, profileId === ''),
      undefined,
      sshRouteOf(profileId, host, user, port),
    )
    return this.buildSSHPane(
      identity,
      { profileId, host, user, port, name },
      connectionLabel(name, host),
      true,
      undefined,
      aliasSnapshot,
    )
  }

  /**
   * DUPLICATE — a NEW tab beside the row the menu was opened on
   * (nocx-ouru5.1.4): the same directory for a local tab, the same
   * connection for an ssh one.
   *
   * A NEW SESSION, NEVER A MIRROR. Two tabs on one live session would share
   * one screen, one prompt and one set of keystrokes, which is a split view
   * and not a copy; the ticket says so, and the shape below is the same one
   * every other "open this again" path uses — mint an identity, seat the tab,
   * build the chrome, open a session.
   *
   * The chain names the tab, its kind and endpoint. A local copy uses the
   * shell's last verified directory (OSC 7, AD-5), which can reach the pane
   * before the chain confirms its persistence write. A pane with no row is not
   * offered the action at all (Pane.setDuplicable), and a row that somehow
   * arrives without a pane is a no-op rather than an error — the person asked
   * to copy something that has just gone.
   */
  private duplicatePane(paneId: number): void {
    if (!this.layoutAvailable) return
    const pane = this.panes.find((candidate) => candidate.id === paneId)
    if (!pane) return
    const tab = this.layout.tabOf(pane.wireId)
    if (!tab) return
    // A tab holds one pane today (a share below 1 arrives with the split,
    // nocx-8m2x6), so "the pane this row is" is the first of them and there
    // is no second to ask about.
    const source = this.layout.panesOf(tab.id)[0]
    if (!source) return
    const seat: TabSeat = { workspaceId: tab.workspaceId, afterTabId: tab.id, cwd: source.cwd }
    if (source.kind === 'ssh') {
      // HOW THIS PANE WAS OPENED, from the pane itself: its own constructor
      // arguments are the one record of the saved connection, because the
      // chain stores where a pane applies and not which profile it came from.
      // Reading the ENDPOINT back instead would lose the port and the
      // credentials — a duplicate that dialled the default ssh port of the
      // same host is a different service, not a copy.
      const content = pane.content
      const ssh = content instanceof TerminalContent ? content.sshOptions() : null
      if (ssh === null || ssh.host === '') {
        log.warn('nocx: an ssh tab was asked to duplicate with nothing to connect to', {
          pane: source.id,
        })
        return
      }
      // NO cwd: a far login shell starts where that host says, and the wire
      // refuses one on an ssh open for exactly this reason.
      //
      // A DIRECT-HOST copy rebuilds its endpoint from the pane's own record,
      // so a copy of `ssh://workbox:22` stays a destination that names 22
      // (nocx-u0yy1). A saved profile keeps the identifier and the endpoint it
      // was opened from: its port belongs to the profile.
      //
      // And the copy carries the ROUTE its source was opened at, so the copy
      // restores by id rather than by string-matching an endpoint
      // (nocx-oalo1.9.2, carrying nocx-yrgxc).
      const endpoint =
        ssh.profileId === '' ? endpointOf(ssh.host, ssh.user, ssh.port, true) : source.endpoint
      const identity = this.mintPane(
        'ssh',
        endpoint,
        {
          ...seat,
          cwd: '',
        },
        sshRouteOf(ssh.profileId, ssh.host, ssh.user, ssh.port),
      )
      this.buildSSHPane(identity, ssh, ssh.host)
      return
    }
    const liveCwd =
      pane.content instanceof TerminalContent ? pane.content.lastVerifiedLocalCwd : null
    const cwd = liveCwd ?? source.cwd
    log.info('nocx: duplicating a tab', { pane: source.id, kind: source.kind, cwd })
    this.buildLocalPane(this.mintPane('local', null, { ...seat, cwd }))
  }

  /** The chrome and content of an SSH pane with a given identity — one
   *  implementation for a connection the user just opened and one the chain
   *  already holds, because "an ssh pane" must not mean two things any more
   *  than "a local pane" may (see buildLocalPane). */
  private buildSSHPane(
    identity: PaneIdentity,
    sshOpts: {
      profileId: string
      host: string
      user?: string
      port?: number
      name?: string
      restore?: boolean
    },
    title: string,
    activateNow = true,
    /** As buildLocalPane's: the claim that takes back a connection the
     *  coordinator is still holding, rather than making a second one to the
     *  same host beside it. */
    adoptSession?: () => Promise<SessionHandle | null>,
    /** An alias row's config snapshot, for "Save as connection" only — never
     *  sent on the open and never stored in the layout (nocx-u0yy1). */
    aliasSnapshot?: AliasSnapshot,
  ): Pane {
    const { host, user, port } = sshOpts
    const paneRef = { current: undefined as Pane | undefined }
    const content = new TerminalContent(
      this.client,
      identity,
      this.clipboard,
      this.gate,
      this.banner,
      this.profileClient,
      (tooltip) => paneRef.current?.updateTooltip(tooltip),
      sshOpts,
      {
        onSubtitleChange: (subtitle) => paneRef.current?.updateSubtitle(subtitle),
        // A tool call in an answer names the session it touched by the
        // pane's own name (nocx-vnzek). Only this manager can answer it —
        // the session may be another pane's.
        sessionName: (id) => this.sessionDisplayName(id),
        adoptSession,
        onAdoptabilityChange: (adoptable: boolean) => {
          const pane = paneRef.current
          if (!pane) return
          if (adoptable) {
            // The snapshot is what the config said about this alias; a row
            // with no snapshot (a hand-typed host) uses the values the open
            // itself carried.
            pane.setAdoptState(true, () =>
              this._adoptAlias(
                host,
                user ?? aliasSnapshot?.user,
                port ?? aliasSnapshot?.port,
                pane,
              ),
            )
          } else {
            pane.setAdoptState(false, () => {})
          }
        },
        onWarningChange: (warning, label) => paneRef.current?.setWarningState(warning, label),
        onRemoteChange: (remote) => paneRef.current?.updateRemote(remote),
        outputRecording: this.recordingSource(),
        sessionHome: this.sessionHome,
        createBranchSource: this.createBranchSource,
        onProgramTitleChange: (programTitle) => paneRef.current?.updateProgramTitle(programTitle),
        onPaneObservationChange: (state, children) =>
          paneRef.current?.updatePaneObservation(state, children),
        onConnectionConditionChange: (condition) =>
          paneRef.current?.updateConnectionCondition(condition),
        onActiveOriginChange: () => this.onActivePaneChange?.(),
        onPortsTargetChange: () => this.onActivePaneChange?.(),
        onInspectStep: this.onInspectStep,
        onStepSourceRemoved: this.onStepSourceRemoved,
        onVaultSealed: this.onVaultSealed,
        onHostKeyError: this.onHostKeyError,
        onHelperConsentAsk: this.onHelperConsentAsk,
        onSetupVault: this.onSetupVault,
        onCreateSecret: this.onCreateSecret,
        onSnippetChord: this.onSnippetChord,
        snippets: this.snippets,
        onSnippetAccepted: this.onSnippetAccepted,
        onOpenAgentSettings: this.onOpenAgentSettings,
        onManagePermissions: this.onManagePermissions,
        onOpenHostSettings: this.onOpenHostSettings,
      },
    )
    const descriptor: ContentDescriptor = {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'ssh', profileId: sshOpts.profileId, host, user },
      supportsAttention: true,
      defaultTitle: title,
    }
    const pane = this.addPane(content, descriptor, identity.paneId, activateNow)
    paneRef.current = pane
    return pane
  }

  /**
   * The profile a "save this host as a connection" action should end on: the
   * one already saved at that destination, or a newly created one.
   *
   * Both actions used to call `createProfile` unconditionally, and the backend
   * mints an id per call — so the same host saved twice made two profiles
   * nobody could tell apart. "Is this already saved" is
   * `findConnectionCollisions`'s question (ALX-3576 §5), asked of the same
   * list the Connections page shows, so the pane and the editor cannot answer
   * it differently.
   */
  private async resolveProfileFor(
    profile: SSHProfile,
  ): Promise<{ saved: SSHProfile; created: boolean }> {
    let existing: SSHProfile | undefined
    try {
      const profiles = await this.profileClient.listProfiles()
      existing = findConnectionCollisions(profile, profiles, []).target
    } catch (err) {
      // A list that cannot be read is not a reason to refuse the save: the
      // guard is a courtesy, the backend is still the authority on what a
      // profile is, and the next open shows what exists.
      const message = err instanceof Error ? err.message : String(err)
      log.warn('nocx: could not check for an existing connection', {
        host: profile.options.host,
        error: message,
      })
    }
    if (existing) return { saved: existing, created: false }
    return { saved: await this.profileClient.createProfile(profile), created: true }
  }

  /** Adopt an SSH alias as a saved nocx profile. Creates the profile and switches
   *  the tab to track the saved profile. */
  private _adoptAlias(
    host: string,
    user: string | undefined,
    port: number | undefined,
    tab: Pane,
  ): void {
    const profile = adoptAliasProfile(host, user, port)

    void this.resolveProfileFor(profile)
      .then(({ saved, created }) => {
        // Use what the backend returned: the id is minted there, so `profile.id`
        // is still empty here.
        tab.setAdoptState(false, () => {})
        if (!created) {
          log.info('nocx: alias already saved', { host, profileId: saved.id })
          showToast({
            level: 'info',
            message: t('panes.connection.alreadySaved', 'Already saved as "{name}"', {
              name: saved.name,
            }),
          })
          return
        }
        log.info('nocx: alias adopted', { host, profileId: saved.id })
        showToast({
          level: 'success',
          message: t('panes.connection.saved', 'Saved "{host}" as a connection', { host }),
        })
      })
      .catch((err: unknown) => {
        const message = err instanceof Error ? err.message : String(err)
        log.error('nocx: alias adoption failed', { host, error: message })
        showToast({
          level: 'danger',
          message: t('panes.save.failed', 'Could not save: {message}', { message }),
        })
      })
  }

  /** Open a hand-typed ssh target as a saved nocx connection: build the
   *  profile from the host the pane walked into (adoptAliasProfile — the
   *  backend mints the id, so createProfile's record is the id source) and
   *  open a NEW tab on the saved profile. A new tab is deliberate: the
   *  current tab's ssh is a child of the local shell, nocx owns no channel
   *  on it, and re-scoping that tab to a profile with no session would land
   *  the Ports panel on "open a session first" — the tab on the saved
   *  profile connects immediately, so Ports works and Forward exists there
   *  (W2). */
  openAsConnection(host: string, user: string | undefined): void {
    const profile = adoptAliasProfile(host, user, undefined)
    void this.resolveProfileFor(profile)
      .then(({ saved, created }) => {
        this.newSSHPane(saved.id, host, user)
        if (!created) {
          log.info('nocx: opened the connection already saved for this host', {
            host,
            profileId: saved.id,
          })
          showToast({
            level: 'info',
            message: t('panes.connection.openedExisting', 'Opened existing connection "{name}"', {
              name: saved.name,
            }),
          })
          return
        }
        log.info('nocx: opened host as a connection', { host, profileId: saved.id })
        showToast({
          level: 'success',
          message: t('panes.connection.opened', 'Opened "{host}" as a connection', { host }),
        })
      })
      .catch((err: unknown) => {
        const message = err instanceof Error ? err.message : String(err)
        log.error('nocx: open-as-connection failed', { host, error: message })
        showToast({
          level: 'danger',
          message: t('panes.connect.failed', 'Could not connect to {host}: {message}', {
            host,
            message,
          }),
        })
      })
  }

  /**
   * Open a tab with the given content, deduplicating by singletonKey.
   * If a tab with the same singletonKey already exists, activates it.
   */
  openPane(content: PaneContent, descriptor: ContentDescriptor): Pane {
    if (descriptor.singletonKey) {
      const existing = this.panes.find((t) => t.descriptor.singletonKey === descriptor.singletonKey)
      if (existing) {
        void this.activate(existing)
        return existing
      }
    }
    // Every pane gets a wire identity — a view pane carries no captures, but
    // the chrome must still be able to announce a close (nocx-tsajw). It is
    // NOT registered in the layout chain: Settings and the file viewer are
    // surfaces the window shows, not durable panes with a cwd and a pipe, and
    // storing one would put a row in the chain that no restore could reopen.
    const pane = this.addPane(content, descriptor, uuidv7())
    // AND THE STRIP IS RE-SORTED, because nothing else will. Every other
    // path into the strip's order arrives through the layout store's change
    // notification, and opening a surface changes no layout — so the new row
    // simply stayed where it was appended, which is the end of the rail,
    // under the last workspace's heading. syncStripOrder is where "ungrouped
    // rows open the strip" is decided; this is the one caller that has to ask
    // for it by hand.
    if (this.layoutAvailable) this.syncStripOrder()
    return pane
  }

  /**
   * Internal: create a Tab, wire lifecycle, add to model, and — unless the
   * caller says otherwise — bring it to the front.
   *
   * STARTING AND ACTIVATING ARE TWO THINGS, and they were one. `activate` is
   * the only caller of `Pane.start`, so making a pane also meant putting it
   * in front; a restore, which makes one pane per stored row, therefore
   * activated all of them in turn and left the window on whichever row came
   * last — the last workspace's tab, never the one the person was in. Every
   * pane also went through the MRU stack and through active on its way past.
   *
   * A pane that is not activated is started here instead. It mounts hidden,
   * which is the state every background tab is in anyway (`visibility:
   * hidden` keeps the box measurable, so the renderer still has dimensions),
   * and its shell runs — an agent in a workspace nobody is looking at has to
   * keep working.
   */
  private attachDisplayChange(pane: Pane): void {
    pane.onDisplayChange = () => {
      this.tabStrip.refreshPane(pane)
      for (const listener of this.displayRevisionListeners) listener()
    }
  }

  private addPane(
    content: PaneContent,
    descriptor: ContentDescriptor,
    wireId: string,
    activateNow = true,
  ): Pane {
    const pane = new Pane(content, descriptor, this.nextPaneId++, wireId)

    this.panes.push(pane)
    this.panesChanged()
    this.panesContainer.append(pane.pane)
    // B.5: start observing pane geometry once it's in the DOM.
    pane.setupViewportObserver()

    pane.onCloseRequested = () => void this.closePane(pane)
    // A settled pane, reported to the pipeline (ADR-0047). Wired HERE and
    // not in Pane for the same reason the close intent is: a Pane holds no
    // client. Its OWN method, because kind is stamped from the method
    // invoked — notify.paneWorkFinished is what makes this heuristic, and
    // there is no argument here or on NotifyClient by which it could become
    // a kind that reaches push.
    //
    // Fire-and-forget and fail-quiet, exactly as the bell is. Every refusal
    // is final rather than retryable: the method missing means a backend
    // built without the pipeline, and an unknown session means the pane
    // reattached inside the settle window, which is a notification that
    // should not happen rather than one to try again.
    pane.onWorkFinished = (sessionId) => {
      void new NotifyClient(this.client.dispatcher)
        .paneWorkFinished({ sessionId })
        .catch((err: unknown) => {
          log.warn('nocx: finished work not reported', {
            sid: sessionId,
            error: err instanceof Error ? err.message : String(err),
          })
        })
    }
    this.attachDisplayChange(pane)
    this.tabStrip.addPane(pane, !this.pendingDuplicateRows.has(wireId))
    // Later renderer-created tabs choose no panel, including SSH and duplicates.
    // Startup builds without activation and supplies its own default instead.
    if (activateNow && this.tabIdOfCreatedPane.has(wireId)) {
      this.setPanePanel(pane, { view: '', collapsed: true })
    }
    if (activateNow) {
      void this.activate(pane)
    } else {
      void pane.start()
    }
    return pane
  }

  /** Swap the TabStrip at runtime without restarting.  Transfers all
   *  existing tabs to the new strip, wires intents, and preserves the
   *  active-tab state.  The old strip's DOM is removed. */
  replaceStrip(newStrip: TabStrip): void {
    // Detach the old strip: clear intents so late callbacks are no-ops.
    const old = this.tabStrip
    old.onActivate = null
    old.onClose = null
    old.onNewPane = null
    old.onReorder = null
    old.onRename = null
    old.onRecolour = null
    old.onPin = null
    old.onDuplicate = null
    old.onSwitchWorkspace = null
    old.onNewWorkspace = null
    old.onOpenOverview = null
    old.workspaceMenuRows = null
    old.onCloseWorkspace = null

    // Determine the old and new mount hosts based on orientation.
    // This handles both horizontal→vertical and vertical→horizontal transitions.
    const oldHost = this.hostFor(old)
    const newHost = this.hostFor(newStrip)
    // and let the old Solid root go. Clearing the host below removes what it
    // drew; without disposing the root, the old strip stays subscribed to
    // signals nothing will read, holding its observers and its release timer.
    old.unmount()

    // Clear the old host and strip everything setupContainer put on it.
    // The class matters for layout: when switching vertical→horizontal,
    // #vertical-tabstrip must not keep .tabstrip-vertical or it leaves a 240px
    // empty column. The ARIA attributes matter for the accessibility tree:
    // an emptied host that keeps role="tablist" is a second, empty tablist
    // sitting beside the real one, which is worse than no tablist at all.
    while (oldHost.firstChild) {
      oldHost.removeChild(oldHost.firstChild)
    }
    oldHost.classList.remove('tabstrip-vertical')
    oldHost.removeAttribute('role')
    oldHost.removeAttribute('aria-label')
    oldHost.removeAttribute('aria-orientation')

    // Mount the new strip on the correct host.
    newStrip.mount(newHost)

    // Transfer every existing pane into the new strip.
    for (const pane of this.panes) {
      newStrip.addPane(pane, !this.pendingDuplicateRows.has(pane.wireId))
    }

    // Wire new strip intents.
    this.wireStrip(newStrip)

    // Restore active-pane state.
    if (this.activePane) {
      newStrip.setActive(this.activePane.id)
    }

    this.tabStrip = newStrip
    // The two strips draw DIFFERENT SETS: the vertical one shows every
    // workspace as a tree, the horizontal one the current workspace behind a
    // chip. So the new strip is given the chain's answer for its own
    // orientation rather than inheriting the old one's rows — which is also
    // what puts the headings and the chip up, since neither transferred with
    // the panes.
    if (this.layoutAvailable) this.syncStripOrder()
  }

  private wireStrip(strip: TabStrip): void {
    strip.onActivate = (id) => {
      const pane = this.panes.find((t) => t.id === id)
      if (pane) void this.activate(pane)
    }
    strip.onClose = (id) => {
      const pane = this.panes.find((t) => t.id === id)
      if (pane) void this.closePane(pane)
    }
    strip.onNewPane = () => this.newPane()
    strip.onReorder = (fromId, toId, before) => this.reorderPane(fromId, toId, before)
    strip.onRename = (id) => void this.renameTab(id)
    strip.onRecolour = (id, colour) => void this.recolourTab(id, colour)
    strip.onPin = (id, pinned) => void this.pinTab(id, pinned)
    // THE MENU'S DUPLICATE (nocx-ouru5.1.4). The strip names the row; what a
    // copy of that pane is — its directory, its connection, the workspace it
    // goes in — is this model's, because it is the one holding the chain.
    strip.onDuplicate = (id) => this.duplicatePane(id)
    strip.onSwitchWorkspace = (workspaceId) => this.switchWorkspace(workspaceId)
    strip.onNewWorkspace = () => void this.newWorkspace()
    // Set by the composition root, which owns the overview's lifetime — the
    // PaneManager supplies the port and never holds the surface (nocx-edhcu).
    strip.onOpenOverview = () => this.onOpenOverview?.()
    strip.workspaceMenuRows = (workspaceId) => this.workspaceMenuRows(workspaceId)
    // The heading's close mark and the menu's "Close workspace" row are one
    // action with one owner — neither the strip nor the menu decides what
    // happens to the panes inside.
    strip.onCloseWorkspace = (workspaceId) => void this.closeWorkspaceById(workspaceId)
    strip.onMoveWorkspace = (movedId, targetId, before) =>
      void this.moveWorkspaceBeside(movedId, targetId, before)
  }

  // ── decoration: asked for here, decided by the backend ────────────────

  /**
   * Rename the tab a pane is in, or clear the name.
   *
   * Cancelling and clearing are DIFFERENT answers and the prompt keeps them
   * apart: null is "I changed my mind" and an empty string is "take the name
   * off", which puts the tab back to the label its panes give it (§4.5) — a
   * real product state and the normal one.
   */
  private async renameTab(paneId: number): Promise<void> {
    const tab = this.tabFor(paneId)
    if (!tab) return
    const draft = await showTabEditDialog(tab.name ?? '', tab.colour ?? null)
    if (draft === null) return
    const name = draft.name === '' ? null : draft.name
    // TWO FACTS, TWO CALLS, AND ONLY WHAT CHANGED. The wire has a method per
    // fact (§4.5) and this dialog can answer both at once, so the alternative
    // was one call that always sends both — which would write a colour every
    // time somebody edited a name, and make every rename a recolour in the
    // store's history.
    if (name !== (tab.name ?? null)) {
      await this.ask(() => this.layout.rename(tab.id, name), 'Could not rename the tab')
    }
    if (draft.colour !== (tab.colour ?? null)) {
      await this.ask(() => this.layout.recolour(tab.id, draft.colour), 'Could not colour the tab')
    }
  }

  /**
   * The rows a workspace's own menu offers (nocx-isoph.7).
   *
   * THE ROWS ARE BUILT ONCE, in workspace-menu.ts, and this method only says
   * what set they are about. The chip's switcher appends the same rows for the
   * workspace in front of it, so the two placements cannot come to disagree
   * about what a workspace may do — which they would first do over the rule
   * that the default offers nothing at all.
   *
   * The set is the BACKEND's list, never `workspaceRows()`: a reorder must be
   * a permutation of what the store holds, and the display list can carry a
   * synthesised default row the store has not written yet.
   */
  private workspaceMenuRows(workspaceId: string): WorkspaceMenuRow[] {
    if (!this.layoutAvailable) return []
    return workspaceActionRows(
      workspaceId,
      {
        // THE DEFAULT IS NOT IN THE SET, because it is not in the order: the
        // wire takes a permutation of the user-made workspaces and the
        // default keeps position 0 (content.ReorderWorkspaces). Sending it
        // was refused by the transport — its id is the reserved
        // `workspace:default` rather than a UUIDv7 — so every move failed
        // with "ids must be a UUIDv7", which named the wrong half.
        ids: this.layout
          .workspaces()
          .map((w) => w.id)
          .filter((id) => id !== this.layout.defaultWorkspaceId()),
        defaultWorkspaceId: this.layout.defaultWorkspaceId(),
      },
      {
        onRename: (id) => void this.renameWorkspace(id),
        onReorder: (ids) => void this.reorderWorkspaces(ids),
        onClose: (id) => void this.closeWorkspaceById(id),
      },
    )
  }

  /**
   * Rename a workspace.
   *
   * UNLIKE A TAB, A WORKSPACE MAY NOT LOSE ITS NAME. A tab with no name falls
   * back to the label its panes give it (§4.5); a workspace has no such
   * fallback and the backend refuses a blank one, so an empty answer here is
   * a cancel rather than a clear. The prompt is seeded with the current name
   * because renaming is almost always an edit.
   */
  private async renameWorkspace(workspaceId: string): Promise<void> {
    const current = this.layout.workspaces().find((w) => w.id === workspaceId)
    if (!current) return
    const draft = await showWorkspaceEditDialog(current.name, current.colour ?? null)
    if (draft === null || draft.name === '') return
    if (draft.name !== current.name) {
      await this.ask(
        () => this.layout.renameWorkspace(workspaceId, draft.name),
        'Could not rename the workspace',
      )
    }
    if (draft.colour !== (current.colour ?? null)) {
      await this.ask(
        () => this.layout.recolourWorkspace(workspaceId, draft.colour),
        'Could not colour the workspace',
      )
    }
  }

  /**
   * Put one workspace beside another — the heading drag.
   *
   * The WHOLE order is computed here and sent whole, exactly as the menu's
   * Move up / Move down do: the wire takes a permutation and refuses anything
   * else, so "next to that one" has to become a list before it leaves. Both
   * gestures therefore end in the same call, and cannot come to disagree
   * about what the order is.
   *
   * The default is not in the set — it is not a member of the arrangement
   * (§4.2) and the store keeps it at position 0.
   */
  private async moveWorkspaceBeside(
    movedId: string,
    targetId: string,
    before: boolean,
  ): Promise<void> {
    const defaultId = this.layout.defaultWorkspaceId()
    const ids = this.layout
      .workspaces()
      .map((w) => w.id)
      .filter((id) => id !== defaultId)
    if (movedId === defaultId || targetId === defaultId) return
    const from = ids.indexOf(movedId)
    const to = ids.indexOf(targetId)
    if (from === -1 || to === -1) return
    const next = [...ids]
    next.splice(from, 1)
    next.splice(insertionIndex(from, to, before), 0, movedId)
    if (next.every((id, i) => id === ids[i])) return
    await this.reorderWorkspaces(next)
  }

  private async reorderWorkspaces(ids: readonly string[]): Promise<void> {
    await this.ask(() => this.layout.reorderWorkspaces(ids), 'Could not reorder the workspaces')
  }

  private async recolourTab(paneId: number, colour: string | null): Promise<void> {
    const tab = this.tabFor(paneId)
    if (!tab) return
    await this.ask(() => this.layout.recolour(tab.id, colour), 'Could not colour the tab')
  }

  private async pinTab(paneId: number, pinned: boolean): Promise<void> {
    const tab = this.tabFor(paneId)
    if (!tab) return
    await this.ask(() => this.layout.pin(tab.id, pinned), 'Could not pin the tab')
  }

  /** The layout row behind a strip entry, or undefined when there is none —
   *  a Settings pane, or any pane at all while the layout store is down. */
  private tabFor(paneId: number) {
    const pane = this.panes.find((p) => p.id === paneId)
    return pane ? this.layout.tabOf(pane.wireId) : undefined
  }

  /**
   * Run one layout call and report a refusal.
   *
   * Nothing is applied here on success: the store writes the answer into the
   * cache and the cache's change notification redraws. That is what keeps a
   * refused call from moving anything — there is no optimistic step to undo.
   */
  private async ask(call: () => Promise<void>, whatFailed: string): Promise<boolean> {
    try {
      await call()
      return true
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      log.error('nocx: ' + whatFailed, { error: message })
      showToast({ level: 'danger', message: `${whatFailed}: ${message}` })
      return false
    }
  }

  /**
   * Close a pane. If it was the active pane, activates the MRU pane.
   * Closing the last pane opens a fresh terminal — view panes have no
   * restoreDescriptor and are never the automatic replacement.
   *
   * A pane with LIVE DESCENDANTS asks first (nocx-wtv3p, design D6): the
   * prompt names the tabs this one opened that are still running, and says
   * that closing leaves them running. It asks rather than decides because a
   * parent's end carries no information about whether its children's work is
   * still wanted — and it never offers to close them, because that would make
   * the parent's end decide theirs, which is the rule itself.
   *
   * Async, and synchronous where it matters: with no descendants nothing is
   * awaited, so the ordinary close still completes within the caller's turn.
   * The ask is the ONE gap, and the pane is re-checked across it — a tab can
   * be closed by something else while a modal is open.
   */
  async closePane(pane: Pane): Promise<void> {
    if (this.panes.indexOf(pane) === -1) return

    const descendants = this.liveDescendantsOf(pane)
    const workMessage = closingTabMessage(this.liveWorkOf(pane))
    const message = [workMessage, descendants.length > 0 ? leftRunningMessage(descendants) : null]
      .filter(Boolean)
      .join(' ')
    if (message) {
      const proceed = await showConfirm(
        message,
        confirmLabels(t('tabs.close', 'Close tab'), t('ui.confirm.cancel', 'Cancel')),
      )
      if (!proceed) return
      // The world moved while the modal was open: this pane may already be
      // gone, and closing it twice would take a tab that has since been
      // recycled under the same index.
      if (this.panes.indexOf(pane) === -1) return
    }
    this.commitClosePane(pane)
  }

  // ── the workspace this window is showing (§4.3, §10) ─────────────────

  /**
   * The workspace whose tabs the horizontal strip is drawing.
   *
   * Derived, with one small piece of viewport state behind it: the workspace
   * last put in front, falling back to the default. It falls back for two
   * reasons and both are ordinary — nothing has been switched to yet, and the
   * workspace that was in front has just been closed. A window is never
   * showing a workspace that does not exist.
   */
  currentWorkspaceId(): string {
    const fallback = this.layout.defaultWorkspaceId()
    const viewed = this.viewedWorkspaceId
    if (viewed === null) return fallback
    return this.layout.workspaces().some((w) => w.id === viewed) ? viewed : fallback
  }

  /**
   * Go to another workspace: unfold it in the strip, and put the tab you were
   * last in back in front.
   *
   * ONE CLICK ON THE PILL IS THE WHOLE OF IT. This used to be reached only
   * through the chip's dropdown, and being a two-step act through a menu is
   * half of what the rework removed; the other half is that the strip now
   * keeps every workspace on screen, so what changes here is which run of
   * tabs is unfolded, never which rows exist.
   *
   * THE TAB IT LANDS ON IS THE MRU ONE, not the first. Coming back to a
   * workspace means coming back to what you were doing in it — landing on its
   * leftmost tab instead would make switching away and back a destructive
   * act for anyone with more than two tabs. The MRU stack is already here and
   * is already the answer this application gives to "which pane next" when
   * one closes, so this is the existing answer applied rather than a second
   * one invented (AD-8 as a habit).
   *
   * A workspace whose panes are all rows the renderer never drew (a restored
   * ssh pane, see adopt) is still switched to — its rows exist and the person
   * asked. Nothing is activated, which is the honest picture of it.
   */
  switchWorkspace(workspaceId: string): void {
    if (!this.layoutAvailable) return
    this.viewedWorkspaceId = workspaceId
    this.renderFromLayout()
    const active = this.activePane
    if (active && this.workspaceOf(active) === workspaceId) return
    const next = this.mruPaneOfWorkspace(workspaceId)
    if (next) void this.activate(next)
  }

  /** Which workspace a pane's tab is in, or null for a pane the chain does
   *  not hold at all — Settings, a file viewer, a create still in flight. */
  private workspaceOf(pane: Pane): string | null {
    return this.layout.tabOf(pane.wireId)?.workspaceId ?? null
  }

  /** The workspace's most recently active pane, falling back to the first one
   *  it holds. Read off `recentPaneIds`, newest last, so a workspace never
   *  visited answers with its leading tab and one you have worked in answers
   *  with where you left off. */
  private mruPaneOfWorkspace(workspaceId: string): Pane | undefined {
    const members = this.panes.filter((p) => this.workspaceOf(p) === workspaceId)
    for (let i = this.recentPaneIds.length - 1; i >= 0; i--) {
      const pane = members.find((p) => p.id === this.recentPaneIds[i])
      if (pane) return pane
    }
    return members[0]
  }

  /**
   * Create a workspace: ask for the name, mint it with its first tab, and
   * show it.
   *
   * THE DIALOG ASKS FOR A NAME AND A COLOUR (nocx-2mipw), and it is a form
   * rather than a one-line prompt because a workspace is not one thing —
   * building it as a form now is what makes the next field an addition
   * instead of a second rewrite.
   *
   * The name is SUGGESTED and still the person's: the field opens with
   * `Workspace N` selected, so Enter accepts it and a keystroke replaces it.
   * That amends §4.1's "asked for and never invented" — the amendment is
   * recorded at workspace-dialog.tsx rather than left as a silent divergence.
   * A blank name is still refused, here and by the backend.
   *
   * Cancelling is a different answer from an empty name and both mean nothing
   * is created, which is why the dialog resolves null rather than a string.
   */
  async newWorkspace(): Promise<void> {
    if (!this.layoutAvailable) {
      showToast({
        level: 'warning',
        message: t(
          'ws.unavailable',
          'Workspaces are unavailable — the layout store could not be read',
        ),
      })
      return
    }
    const draft = await showWorkspaceCreateDialog(
      this.layout.workspaces().length,
      // Only the colours workspaces actually HOLD. The default's absence is
      // not a colour and must not push the offer around.
      this.layout.workspaces().map((w) => w.colour),
    )
    if (draft === null) return

    const made = this.layout.createWorkspace(draft.name, draft.colour, {
      kind: 'local',
      endpoint: null,
      cwd: '',
    })
    // The window follows the workspace it just made, before the answer: the
    // chrome goes up in the same turn the person pressed the key, and a
    // refusal takes it down again — the same shape as mintPane's.
    this.viewedWorkspaceId = made.workspaceId
    // The same shape mintPane returns, for the same reason: this pane's
    // session must not name a row the backend has not written yet, and the
    // handler that already knows the answer is the one that reports it. The
    // paneRef is the idiom buildLocalPane and newSSHPane already use — the
    // handler must reach the chrome, and the chrome cannot be built until
    // the readiness it waits on exists.
    const paneRef = { current: undefined as Pane | undefined }
    this.tabIdOfCreatedPane.set(made.paneId, made.tabId)
    const registered = made.created.then(
      () => {
        this.registered.add(made.paneId)
        this.tabIdOfCreatedPane.delete(made.paneId)
        return true
      },
      (err: unknown) => {
        this.tabIdOfCreatedPane.delete(made.paneId)
        this.unconfirmedPanels.delete(made.tabId)
        this.panelsAwaitingRow.delete(made.tabId)
        const message = err instanceof Error ? err.message : String(err)
        log.error('nocx: the backend refused a workspace', { error: message })
        showToast({
          level: 'danger',
          message: t('panes.createWorkspace.failed', 'Could not create the workspace: {message}', {
            message,
          }),
        })
        this.viewedWorkspaceId = null
        if (paneRef.current) this.dropChrome(paneRef.current)
        return false
      },
    )
    paneRef.current = this.buildLocalPane({ paneId: made.paneId, registered })
    await registered
  }

  /**
   * Close the workspace this window is showing.
   *
   * TWO CALLS, AND NEITHER IS OPTIONAL. `closeWorkspace` below asks the
   * person — naming what is live before anything dies — and tears down the
   * chrome and the sessions of the members that are on screen. Then
   * `workspaces.close` takes the CONTAINER on the backend, in one
   * transaction: the workspace, its tabs and their panes, including the rows
   * this renderer never drew. Closing only what is drawn would leave an ssh
   * row and the workspace holding it standing.
   *
   * The default workspace is never closable and the affordance does not
   * exist (§4.2), so this refuses without asking rather than asking and then
   * refusing.
   */
  /**
   * Close a workspace, named by id.
   *
   * IT TAKES THE ID RATHER THAN CLOSING "THE CURRENT ONE" (nocx-isoph.7). The
   * chip closes the workspace it is showing and a vertical heading closes the
   * one it heads — and a vertical strip shows several at once, so "current"
   * cannot be the parameter. Both reach this through the shared menu rows,
   * which supply the subject; a second close path would be a second place
   * holding the confirm, the membership walk and the default's refusal, and
   * those three are exactly what must not drift apart.
   *
   * Returns true only after the backend accepted the close. A confirmation
   * cancellation, default-workspace refusal or backend error is false so a
   * caller such as Mission Control can keep its surface open.
   */
  async closeWorkspaceById(id: string): Promise<boolean> {
    if (!this.layoutAvailable) return false
    if (id === this.layout.defaultWorkspaceId()) return false

    // Membership is resolved by the CACHE OF THE CHAIN (LayoutStore), and
    // mapped onto chrome here: a row with no pane on screen has nothing to
    // tear down and is still a member, which is what the wire call is for.
    const members = this.layout
      .panesOfWorkspace(id)
      .map((row) => this.panes.find((p) => p.wireId === row.id))
      .filter((pane): pane is Pane => pane !== undefined)

    const name = this.workspaceLabel(id) ?? ''
    if (!(await this.closeWorkspace(name, members))) return false
    return this.ask(
      () => this.layout.closeWorkspace(id).then(() => undefined),
      'Could not close the workspace',
    )
  }

  /**
   * Close a workspace: every tab it holds goes, and the question that
   * precedes them NAMES what is live among them (nocx-isoph.6, design §4.1
   * and D6). "Close 4 tabs?" is a number nobody can weigh; that one of them
   * is a running deploy and another an ssh session into production is what
   * the answer actually turns on.
   *
   * The SAME ask as `closePane`'s, deliberately — one confirm path for
   * closes, one place where the renderer stops and asks. What differs is the
   * sentence, because the rule differs: closing a tab LEAVES its descendants
   * running (D6), and closing a workspace takes its members with it.
   *
   * `members` are the workspace's tabs, resolved by the caller: membership is
   * a fact the BACKEND owns (§4.4 — the session registry is the lifecycle
   * authority) and the renderer's cache of it arrives with nocx-isoph.4. This
   * method owns the ask and the close, and deliberately not the lookup.
   *
   * Returns whether the person said yes — a caller that must also tell the
   * backend (`workspaces.close`) needs to know, and must never send it before
   * the answer.
   *
   * NOTHING IS TORN DOWN BEFORE THE ANSWER. The close begins after the await
   * and not one step of it before, so cancelling leaves every tab, pane and
   * live session exactly as it was.
   */
  async closeWorkspace(name: string, members: readonly Pane[]): Promise<boolean> {
    const open = members.filter((pane) => this.panes.indexOf(pane) !== -1)
    const proceed = await showConfirm(
      closingWorkspaceMessage(
        name,
        open.map((pane) => this.liveWorkOf(pane)),
      ),
      confirmLabels(
        t('panes.confirm.closeWorkspace', 'Close workspace'),
        t('ui.confirm.cancel', 'Cancel'),
      ),
    )
    if (!proceed) return false
    for (const pane of open) {
      // The world moved while the modal was open: a member may already be
      // gone, and closing it twice would take a pane that has since been
      // recycled under the same index. Re-checked per member, not once for
      // the set — they close one at a time.
      if (this.panes.indexOf(pane) === -1) continue
      // commitClosePane, not closePane: the person has just been asked about
      // this whole set, and asking again per member — once for the workspace
      // and once for every tab in it that opened another — is how a prompt
      // that matters gets dismissed by reflex. The prohibition it enforces is
      // untouched: a descendant OUTSIDE this workspace is not a member and is
      // not closed here.
      this.commitClosePane(pane)
    }
    return true
  }

  /** What one member tab of a workspace is doing, for the sentence that names
   *  it. Composed here for the same reason the lineage node is: live-work.ts
   *  owns the naming, the content answers for itself, and only the pane layer
   *  knows what the strip calls the tab. A content with no such capability —
   *  Settings, a viewer — is a tab that closes and is running nothing. */
  private liveWorkOf(pane: Pane): WorkspaceMember {
    const work = pane.content.liveWork?.() ?? null
    return {
      label: pane.displayTitle,
      command: work?.command ?? null,
      host: work?.host ?? null,
    }
  }

  /**
   * The live tabs this pane opened, at any depth, as the BACKEND admitted the
   * edges (nocx-9hu9d). Composed here because lineage.ts owns the walk and
   * the pane layer owns the labels: a content knows its session, never what
   * the strip calls its tab.
   *
   * Provenance only (ADR-0020 §5). It is read to describe what a close leaves
   * behind and for nothing else — never to decide that one tab may act on
   * another, which the backend refuses in any case
   * (internal/transport/ws_lineage_prohibitions_test.go).
   */
  private liveDescendantsOf(pane: Pane): LineageNode[] {
    const nodes: LineageNode[] = []
    let root: string | null = null
    for (const p of this.panes) {
      const edge = p.content.lineage?.()
      if (!edge) continue
      nodes.push({ ...edge, label: p.displayTitle })
      if (p === pane) root = edge.sessionId
    }
    if (root === null) return []
    return liveDescendants(root, nodes)
  }

  /**
   * The close itself, once it is settled that it happens.
   *
   * TWO MESSAGES, AND THEY ARE DIFFERENT ACTS (nocx-isoph.4). The
   * notification tells the capture registry that a scope is over — it touches
   * no store and needs no answer. panes.close removes the pane from the
   * durable chain, in a transaction that can also take the tab it emptied,
   * that tab's workspace, and mint a replacement tab. The renderer learns
   * what is left by asking, which the store's close does for it: what used to
   * be "if that was the last pane, open a fresh one" is now the backend's
   * replacement, adopted like any other row.
   *
   * Synchronous in signature on purpose. A caller closing several panes — the
   * workspace close asks once about the whole set — must not have to await
   * one before teaching the next, and the chrome teardown is what the user
   * sees; the wire call catches up.
   */
  private commitClosePane(pane: Pane): void {
    const index = this.panes.indexOf(pane)
    if (index === -1) return

    // Sent before the DOM teardown — a dropped notification is covered by the
    // transport-disconnect trigger, which is the same destruction.
    this.client.notifyPaneClosed(pane.wireId)

    const wasActive = pane === this.activePane
    this.removeFromRecent(pane.id)

    pane.close('end-session')
    pane.pane.remove()
    this.tabStrip.removePane(pane.id)
    this.panes.splice(index, 1)
    this.panesChanged()
    // NO TAB IS IN FRONT once the front one has gone, until one is activated.
    // Left pointing at the removed pane the field is a fact about nothing,
    // and the replacement the backend mints cannot be told apart from a tab
    // this window is merely drawing (nocx-v408b).
    if (wasActive) this.activePane = null

    if (this.layoutAvailable && this.layout.tabOf(pane.wireId)) {
      void this.ask(() => this.closeThroughChain(pane.wireId), 'Could not close the tab')
    } else if (this.panes.length === 0) {
      // No chain to ask, so the old rule stands: the window is never empty.
      this.newPane()
      return
    }

    if (wasActive) {
      const mruPane = this.popRecent()
      if (mruPane) {
        void this.activate(mruPane)
      }
    }
  }

  /**
   * Close a pane through the chain, and put the window's tab in front when
   * the close minted the replacement (nocx-v408b).
   *
   * THE REPLACEMENT IS ADOPTED, NOT ACTIVATED, and that is right for a
   * restored window: adoption draws what the backend already holds, and which
   * tab was in front is boot's to decide (renderFromLayout, "NOT ACTIVATED").
   * A replacement minted by THIS close is a different fact — the window has
   * just lost the tab it was showing, and the tab the store put in its place
   * is the only one there is. Left unactivated it is drawn and never shown:
   * `.pane` is `visibility: hidden` until it is the active one
   * (styles/base.css), which is a tab with no prompt and nothing to type
   * into.
   *
   * The id is the one this close SENT, so nothing is guessed: the store uses
   * it in the same transaction only when the close would otherwise leave the
   * application with no tab, and a close that leaves tabs behind finds no
   * pane under that id.
   */
  private async closeThroughChain(wireId: string): Promise<void> {
    const replacement = await this.layout.closePane(wireId)
    const front = this.panes.find((candidate) => candidate.wireId === replacement.paneId)
    if (front) await this.activate(front)
  }

  /** Activate a pane: show its pane, mount content, focus. */
  async activate(pane: Pane): Promise<void> {
    if (this.pendingDuplicateRows.has(pane.wireId)) {
      // Start the shell while the previous tab still has its selection and
      // keyboard stop. The layout read will publish this tab before selecting it.
      const pending = this.pendingDuplicateActivation
      const started = pending?.pane === pane ? pending.started : pane.start()
      this.pendingDuplicateActivation = { pane, started }
      return started
    }
    return this.activateVisiblePane(pane)
  }

  private async activateVisiblePane(pane: Pane, started?: Promise<void>): Promise<void> {
    // A selection made while the read is pending takes precedence.
    this.pendingDuplicateActivation = null
    log.info('nocx: PaneManager.activate() called', {
      paneId: pane.id,
      isActive: pane === this.activePane,
    })
    if (pane === this.activePane) {
      pane.focus()
      return
    }

    if (this.activePane) {
      this.pushRecent(this.activePane.id)
    }

    this.activePane?.setActive(false)
    this.activePane = pane
    pane.setActive(true)
    // The window follows the tab that comes to the front, when that tab is in
    // a workspace at all: a Cmd-W landing on the MRU pane in another
    // workspace has to bring the strip with it, or the keyboard is in a tab
    // the strip is not drawing. A view pane (Settings, a viewer) is in no
    // workspace and moves the window nowhere.
    const workspaceId = this.layout.tabOf(pane.wireId)?.workspaceId
    if (workspaceId !== undefined && workspaceId !== this.viewedWorkspaceId) {
      this.viewedWorkspaceId = workspaceId
      if (this.layoutAvailable) this.syncStripOrder()
    }

    this.removeFromRecent(pane.id)
    this.tabStrip.setActive(pane.id)
    // THE TAB IS IN FRONT NOW, before its content has started: chrome that
    // follows the tab (the panel) must not wait for a connection, or the
    // previous tab's panel stays on screen while this one connects.
    this.onActiveTabChange?.()
    // Remember it, so the next launch opens here. Recorded BEFORE the content
    // is started and awaited: what was in front is true from the moment the
    // tab comes forward, and a start that never finishes must not be able to
    // cost the person their position. Fire-and-forget with the rejection
    // swallowed — this is a fact the app writes without being asked, nothing
    // on screen promises it succeeded, and a failed write costs the next
    // launch its tab and never this activation.
    //
    // Only a pane in the durable chain can be remembered: `activeTab` is one
    // durable pane id (ADR-0048), while Settings and the file viewer are view
    // panes with no row (`tabIdOfPane` answers undefined). Recording one of
    // their transient ids would make the next launch look for a pane that is
    // not there and fall back to the first tab instead of the tab left in
    // front.
    if (this.tabIdOfPane(pane)) {
      void this.uiState.save({ activeTab: pane.wireId }).catch(() => {})
    }

    log.info('nocx: pane.setActive(true) called', {
      paneClasses: pane.pane.className,
    })
    const focusBeforeStart = document.activeElement
    await (started ?? pane.start())
    if (this.activePane !== pane) return
    if (this.canFocusAfterStart(pane, focusBeforeStart)) {
      pane.focus()
    }
    this.onActivePaneChange?.()
  }

  /** True when focusing `pane` after an async `pane.start()` will not steal
   *  focus from an element focused outside the pane while start was pending
   *  (nocx-8hpdi). */
  private canFocusAfterStart(pane: Pane, focusBeforeStart: Element | null): boolean {
    const active = document.activeElement
    if (active === null || active === document.body || active === document.documentElement) {
      return true
    }
    if (pane.pane.contains(active)) return true
    return active === focusBeforeStart
  }

  /**
   * Activate the nth tab the window is SHOWING.
   *
   * Cmd+1..9 is workspace-scoped since the chip (§4.3), and it has to be: the
   * horizontal strip draws one workspace's tabs, so the third row a person
   * counts is the third row of that set. Counting every tab in the
   * application would select one they cannot see. nocx-jv3q.1 asserts that
   * grouping does not change what these keys select — grouping does not; the
   * viewport does, and that bead's assertion needs editing to say so.
   */
  activateByIndex(index: number): void {
    const pane = this.stripRows()[index]
    if (pane) void this.activate(pane)
  }

  closeActivePane(): void {
    if (this.activePane) void this.closePane(this.activePane)
  }

  /** The active pane's terminal content, when the active pane is a terminal.
   *  Global actions (the quick-connect "Integrate this shell" item,
   *  the secret picker's insert) target it because the pane's own input
   *  presentation is the only place that knows where text should go;
   *  content itself owns the PROMPT_READY && trusted && owned gate. */
  activeTerminalContent(): TerminalContent | null {
    const content = this.activePane?.content
    return content instanceof TerminalContent ? content : null
  }

  remoteReconnectTargets(): { title: string; terminal: TerminalContent; sessionId: string }[] {
    return this.panes.flatMap(({ content, displayTitle }) => {
      if (!(content instanceof TerminalContent)) return []
      const sessionId = content.remoteBridgeSessionId()
      return sessionId === null ? [] : [{ title: displayTitle, terminal: content, sessionId }]
    })
  }

  /**
   * The tab a (backendId, sessionId) pair names, or undefined.
   *
   * Session -> tab is the RENDERER's question and only the renderer can
   * answer it: the backend's Attribution.Tab is a WebSocket connection id,
   * not a tab. The notification centre asks it to focus the tab an
   * occurrence came from.
   *
   * The backend id is COMPARED, never ignored. Every tab this build opens is
   * on this machine, so the only pair that can match carries
   * internal/commandnames.LocalRoute's value — and an argument that is
   * accepted and dropped silently stops meaning anything by the time the
   * helper lands and a second backend's sessions start arriving with ids of
   * their own.
   *
   * The session comes from the content's own capability, so PaneManager never
   * learns which content class replied — and the capability is `lineage()`,
   * the one that answers what a tab HOLDS, not `activeOrigin()`, which answers
   * which MACHINE a tab speaks for (nocx-2gfh6). The difference is the whole
   * defect: activeOrigin goes silent the moment the shell exits, so a
   * session.ended row — the notification centre's own first source — could
   * never be activated, while its tab was still on the strip with its
   * scrollback readable. A pane is resolvable for exactly as long as it
   * exists, which is what the panel's meta line already claims.
   *
   * Only the session id is read here. The parent edge beside it confers
   * nothing and is not consulted: this answers "which tab is this occurrence
   * from", never "what may one tab do to another" (ADR-0020 §5, lineage.ts).
   */
  /**
   * Say when the answer `findBySession` gives may have changed: a tab opened,
   * or one closed.
   *
   * A SUBSCRIPTION rather than one of the single-slot callbacks above
   * (`onActivePaneChange` and its siblings), and shaped like
   * LayoutStore.onChange, because more than one surface asks this question.
   *
   * NOT the layout chain, though the chain changes at the same moments and
   * the workspace overview subscribes to it: the chain is the BACKEND's
   * projection of the tabs and it is absent on a host whose layout store
   * could not be read, while `panes` is the thing `findBySession` actually
   * reads. One owner for one question (AD-8).
   *
   * It exists because that answer is read by surfaces that OUTLIVE the tab
   * they are about. The notification centre stays mounted while the sidebar
   * is collapsed (sidebar.tsx toggles a class), so a `session.ended` row is
   * built at the moment its own tab is closing; with no way to hear that the
   * tab went, the row kept the answer it got then and went on offering a tab
   * that had closed (nocx-bu8fl).
   */
  onPanesChanged(listener: () => void): () => void {
    this.paneSetListeners.add(listener)
    return () => this.paneSetListeners.delete(listener)
  }

  /** Fired wherever `panes` gains or loses a member, and nowhere else: a
   *  reorder is not a change to the SET, and no surface asking this question
   *  is about order. */
  private panesChanged(): void {
    for (const listener of this.paneSetListeners) listener()
  }

  findBySession(backendId: string, sessionId: string): Pane | undefined {
    if (backendId !== LOCAL_BACKEND_ID || sessionId === '') return undefined
    return this.panes.find((p) => p.content.lineage?.()?.sessionId === sessionId)
  }

  /** The pane whose session matches, when any pane in this window holds it.
   *
   *  `findBySession` above IS that answer, and this is it asked without a
   *  backend id by the three callers below that are window-local by
   *  construction. It used to be a SECOND walk with a second predicate —
   *  `instanceof TerminalContent` plus `sessionId()`, against the other's
   *  `lineage()?.sessionId` — and the two already disagreed (nocx-cf920):
   *  `sessionId()` answers '' for a pane whose session has not opened yet,
   *  `lineage()` answers null, and only the other walk refused the empty id.
   *  So `sessionWhere('')` named a tab, a machine and a directory for a
   *  session no pane held, while `findBySession('')` correctly held its
   *  tongue. One question, one owner (AD-8).
   *
   *  The backend id is this build's own: every tab it opens is on this
   *  machine, which is the same fact `findBySession` states where it compares
   *  the argument it is given. */
  private paneForSession(sessionId: string): Pane | null {
    return this.findBySession(LOCAL_BACKEND_ID, sessionId) ?? null
  }

  /** The terminal content whose session matches, when any pane holds it.
   *  sessionWhere uses this to read the active origin and host label from
   *  the same pane that owns the session. */
  terminalContentForSession(sessionId: string): TerminalContent | null {
    const content = this.paneForSession(sessionId)?.content
    return content instanceof TerminalContent ? content : null
  }

  /** What a session is called TO A PERSON (nocx-vnzek): the pane's own
   *  display title — the words already on the tab and in its tooltip.
   *  Null when no pane in this window holds that session, or when the pane
   *  has no title yet (a pane one round trip old); a caller must treat that
   *  as "cannot be named", never fall back to the id, which is the internal
   *  handle this exists to keep off the screen.
   *
   *  There is no second derivation here: `displayTitle` composes the typed
   *  tab name, the pane's own title and the descriptor's default exactly
   *  once (layout/tab-label.ts), and this is that answer asked by session
   *  rather than by pane. */
  sessionDisplayName(sessionId: string): string | null {
    return this.paneForSession(sessionId)?.displayTitle || null
  }

  /** Where a session IS, for a surface that has to say so in a sentence
   *  (the approval prompt, nocx-njn8s): the tab it is in, the machine its
   *  ACTIVE domain is talking to, and the directory it is in. Null when no
   *  pane in this window holds it — the same "cannot be named" the caller
   *  above returns, and a caller must treat it the same way rather than
   *  printing the id back.
   *
   *  `machine` is `user@host` for a remote domain and '' for a local shell,
   *  and '' is a real answer: the product's words for "here" belong to the
   *  surface, not to this layer. `cwd` is '' the same way, for a session
   *  that has no directory to report (a fresh domain, a lane gap).
   *
   *  `cwdVerified` travels WITH `cwd` and is not optional (nocx-n7xha).
   *  Only a cwd an OSC 7 report confirmed is a claim; the one a session was
   *  opened with is the provider's fallback question (AD-5), and a surface
   *  that prints the second as fact lies at the moment lying costs most.
   *  The pair is `TerminalContent.activeOrigin`'s, which is where the two
   *  are already held together — a caller reading a bare cwd from somewhere
   *  else would be the second derivation this method exists to prevent.
   *
   *  Nothing here is derived: the tab is `sessionDisplayName`, the machine
   *  is `TerminalContent.hostLabel` (what the block header and the close
   *  prompt read), the directory is the origin answer the Files panel
   *  follows. This exists only because a person deciding on a command needs
   *  all of it in one question, and several injected callbacks that could
   *  disagree would be the defect this is fixing, in a new place. */
  sessionWhere(
    sessionId: string,
  ): { tab: string; machine: string; cwd: string; cwdVerified: boolean } | null {
    const tab = this.sessionDisplayName(sessionId)
    if (tab === null) return null
    const content = this.terminalContentForSession(sessionId)
    // Null for a tab whose shell has exited — the pane is still named and
    // still on a machine, and there is no longer a directory to report.
    const origin = content?.activeOrigin() ?? null
    return {
      tab,
      machine: content?.hostLabel() ?? '',
      cwd: origin?.cwd ?? '',
      cwdVerified: origin?.cwdVerified ?? false,
    }
  }

  /** The active pane's PANE element — the always-visible mount the snippet
   *  palette floats in (design §10.1: it must answer when the editor is
   *  hidden, so it cannot live inside the editor root). Null when no tab
   *  is active. */
  activePaneElement(): HTMLElement | null {
    return this.activePane?.pane ?? null
  }

  /** The backend pane id of the active terminal used by ports.*. */
  portsTargetId(): string | null {
    return this.activeTerminalContent()?.portsTargetId ?? null
  }

  /** Find a live SSH pane that can supply listeners for a profile's forward action. */
  portsPaneForProfile(profileId: string): string | null {
    for (const { content } of this.panes) {
      if (
        content instanceof TerminalContent &&
        content.savedProfileId() === profileId &&
        content.activeOrigin()?.kind === 'ssh' &&
        content.portsTargetId !== null
      ) {
        return content.portsTargetId
      }
    }
    return null
  }

  /** When portsTargetId is null because the pane walked into an environment
   *  we cannot enumerate, this names it. '' otherwise (nocx-695k.3). */
  portsUnavailableReason(): string {
    return this.activeTerminalContent()?.portsUnavailableReason ?? ''
  }

  /** The ACTIVE tab's origin for origin-following surfaces (the Files
   *  panel, design §5.4): the tab id from the Tab, the session and kind
   *  from the content's optional capability — never an instanceof branch,
   *  because the seam exists so PaneManager never learns which content
   *  class replied (terminal content answers from its session; viewer
   *  content answers from the binding it was opened with). Null when the
   *  active pane has no origin or its content does not implement the
   *  capability. */
  /** The server-owned endpoint of the pane the panel would speak for, and
   *  its return target (nocx-y5jx1).
   *
   *  The panel is not SSH-only. An active LOCAL terminal names its own
   *  session, the backend routes it through the local helper, and "which
   *  host" is answered by machine-name.ts — the session carries no host
   *  field, and inventing one would be the machine lying about itself.
   *
   *  A terminal owns its target from the moment its tab is selected.
   *  Until it has a session and (for SSH) a host, the target is null.
   *
   *  A tab with no origin at all (Settings, API, a viewer) does NOT
   *  dead-end the panel: the window still has a local machine it can serve,
   *  so the newest local terminal answers. If there is no local session,
   *  the caller can open a terminal to supply one for serverpanel.bootstrap. */
  serverPanelTarget():
    | {
        sessionId: string
        machine: string
        host: string
        /** 1-based position of the terminal that owns this session among the
         *  terminals on the same host, or 0 when it is the only one. The panel's
         *  tab strip uses it so two sessions on one host are told apart by the
         *  terminal they belong to, not by the panel's own position there. A
         *  local target is always 0: there is one local machine. */
        ordinal: number
        paneId: number
        /** How the session was opened, so the panel's header names the host
         *  with the right glyph: a server for SSH, this computer for local. */
        kind: 'ssh' | 'local'
      }
    | 'needs-local-terminal'
    | null {
    const pane = this.activePane
    const origin = pane?.content.activeOrigin?.()
    if (pane && origin?.sessionId) {
      // THE SESSION IS ANSWERED ONLY WHILE A TERMINAL STILL HOLDS IT. A
      // Server Panel tab answers the session it was opened from and goes on
      // answering it after that terminal is closed: routing a module by a
      // session the backend has already ended is a bootstrap it refuses, and
      // the tab in front is not a terminal the answer can go back to. The
      // window's live local terminal answers instead (falling through below),
      // and an SSH session without one has no host to speak for (ALX-3495
      // review).
      const owner = this.paneForSession(origin.sessionId)
      const holder = owner?.content instanceof TerminalContent ? owner : null
      if (origin.kind === 'local' && holder) {
        return {
          sessionId: origin.sessionId,
          machine: thisMachineName(),
          host: thisMachineName(),
          ordinal: 0,
          paneId: holder.id,
          kind: 'local',
        }
      }
      if (origin.kind === 'ssh') {
        // Mid-handshake: the session exists, the host does not yet. That is
        // an SSH answer with nothing to say — never the local machine.
        if (!origin.host || !holder) return null
        // THE NUMBER IS THE TERMINAL'S, AND ONLY A TERMINAL'S. The panel is
        // bound to a session, so the tab that owns that session is the one
        // the title disambiguates (`Services · prod (2)` when a second
        // terminal is on the same host) — never the tab in front, which may
        // be the panel itself. Counting a Server Panel tab (or a file viewer,
        // which answers this origin too) among the terminals also invented a
        // number for a host with one terminal: activating `Services · prod`
        // and asking for another module produced `Services · prod (3)`
        // (ALX-3495).
        const siblings = this.panes.filter((candidate) => {
          if (!(candidate.content instanceof TerminalContent)) return false
          const other = candidate.content.activeOrigin?.()
          return other?.kind === 'ssh' && other.host === origin.host
        })
        const position = siblings.findIndex((candidate) => candidate.id === holder.id)
        return {
          sessionId: origin.sessionId,
          machine: origin.machine ?? origin.host,
          host: origin.host,
          ordinal: siblings.length > 1 && position >= 0 ? position + 1 : 0,
          // The RETURN target is the tab the number belongs to, not the tab
          // that asked: the panel in front is never where a session goes back
          // to, and a method whose `paneId` contradicted its own `ordinal`
          // was a contract disagreeing with itself (ALX-3495 review).
          paneId: holder.id,
          kind: 'ssh',
        }
      }
    }
    if (this.activeTerminalContent() || origin?.kind === 'ssh') return null
    return this.localPanelTarget() ?? 'needs-local-terminal'
  }

  /** The newest TERMINAL of this window holding a local session, as a panel
   *  target — the fallback for a tab that speaks for no session (Settings,
   *  API). Null when the window has no local terminal at all: there is no
   *  session the backend could route, and a call that cannot route must not
   *  be made up.
   *
   *  A TERMINAL, never a tab that merely remembers one. A Server Panel tab
   *  answers the session it was opened from, so it stays the newest local
   *  "origin" in the window after the terminal that owned that session is
   *  closed — and answering from it would name a session the backend has
   *  already ended, in place of a live terminal or of the refusal above.
   *  `siblings` in `serverPanelTarget()` filters the same way and for the
   *  same reason (ALX-3495 review). */
  private localPanelTarget() {
    let best: { paneId: number; sessionId: string } | null = null
    for (const candidate of this.panes) {
      if (!(candidate.content instanceof TerminalContent)) continue
      const origin = candidate.content.activeOrigin?.()
      if (origin?.kind !== 'local' || !origin.sessionId) continue
      if (!best || candidate.id > best.paneId) {
        best = { paneId: candidate.id, sessionId: origin.sessionId }
      }
    }
    if (!best) return null
    return {
      sessionId: best.sessionId,
      machine: thisMachineName(),
      host: thisMachineName(),
      ordinal: 0,
      paneId: best.paneId,
      kind: 'local' as const,
    }
  }

  /** The original terminal tab survives an SSH session replacement. */
  returnToPanelTerminal(paneId: number): void {
    const pane = this.panes.find((candidate) => candidate.id === paneId)
    if (pane) void this.activate(pane)
  }

  activeOrigin(): ActiveOrigin | null {
    const pane = this.activePane
    const origin = pane?.content.activeOrigin?.()
    if (!pane || !origin) return null
    return { paneId: pane.id, ...this.withLiveConnection(origin) }
  }

  /** The CONNECTION a frozen origin rides, read from the terminal tab it was
   *  opened from (ALX-1793 round 1, B1).
   *
   *  A viewer tab (and a diff tab) answers with the origin it was opened from:
   *  `cwdFollow: false`, and no `connection` at all — deliberately, because
   *  this object is a snapshot and a copied connection would go stale. But
   *  every consumer of an origin gates on `helperGate`, which reads a missing
   *  observation as `starting` (ADR-ba6xet1b). Taken at face value that made
   *  activating the viewer of a SERVING SSH file look like a connection whose
   *  helper had not reported: the Files panel held its scope, released the
   *  binding the viewer was reading through, and the viewer died with "Source
   *  unavailable" — on a host that was answering.
   *
   *  The answer is the LIVE terminal of the same session, read at call time and
   *  never copied into the snapshot: the pane that has the connection is the
   *  authority on its axis, and reading it here is what keeps a pause that
   *  happens while the person is looking at the file from being invisible. A
   *  session whose terminal tab is gone has no connection to report, and the
   *  frozen origin is returned as it came.
   *
   *  A PANE with an opinion is left alone: `connection !== undefined` means
   *  the content answered for itself (a terminal always does, even with
   *  null), and `cwdFollow` true means a live terminal, never a snapshot. */
  private withLiveConnection(origin: Omit<ActiveOrigin, 'paneId'>): Omit<ActiveOrigin, 'paneId'> {
    if (origin.cwdFollow || origin.connection !== undefined) return origin
    const connection = this.terminalContentForSession(origin.sessionId)?.activeOrigin?.()
      ?.connection
    // Nothing to add where the live tab has no connection either: the frozen
    // origin stays exactly as its content answered it, which is also what
    // every test and the viewer's own identity compare against.
    if (connection === undefined || connection === null) return origin
    return { ...origin, connection }
  }

  /** The session id of SOME open local pane, or null.
   *
   *  Read at call time and never latched. It replaces a signal in the
   *  composition root that held the first local session ever seen and was
   *  never cleared: a gesture that names a session — a window drop, a
   *  files.open for a collection watch — is refused by the backend when that
   *  session is not open, and the refusal then named a tab the person had
   *  closed and was not thinking about.
   *
   *  ACTIVE is deliberately not the question. The collection watch and the
   *  import drop both want "a local session this window can address", and the
   *  tab in front is not that question — the workbench pane is usually the one
   *  in front while either happens.
   *
   *  A TERMINAL is, and only a terminal. A Server Panel tab answers the
   *  session it was opened from and goes on answering it after that terminal
   *  is closed, so counting every tab's origin would name exactly the session
   *  the caller must be refused — the tab the person closed — which is what
   *  this method's own history is about. `localPanelTarget()` filters the
   *  same way (ALX-3495 review). */
  anyLocalSession(): string | null {
    for (const pane of this.panes) {
      if (!(pane.content instanceof TerminalContent)) continue
      const origin = pane.content.activeOrigin?.()
      if (origin && origin.kind === 'local') return origin.sessionId
    }
    return null
  }

  /** The ACTIVE pane's surface type (B.8) — the seam chrome reads to answer
   *  "what kind of pane is in front" without instanceof tests. The sidebar's
   *  Settings collapse (nocx-3e3b) reads this through the composition root:
   *  the descriptor is the single owner of what a tab is, and neither
   *  activeTerminalContent() (null for viewer tabs too) nor activeOrigin()
   *  (null transiently while a session opens) can tell Settings apart.
   *  Null when no tab is active yet. */
  activeSurfaceType(): SurfaceType | null {
    return this.activePane?.descriptor.surfaceType ?? null
  }

  /** Which module of the server panel the ACTIVE tab is, or null for any
   *  other tab. The rail marks the launcher of the module that is in front,
   *  and this is the one place that fact is read: the tab strip already knows
   *  it per tab, and the rail must not derive it a second way. */
  activeServerPanelModule(): string | null {
    return this.activePane?.content.activeModuleId?.() ?? null
  }

  /**
   * The panel the ACTIVE tab remembers (ADR-x7cvh8e1, `nocx-ouru5.1.18`): the sidebar view
   * it shows and whether its rail is collapsed. Null when the pane is in no
   * chain — Settings and the file viewer are view panes — because there is
   * no row to hold a panel and nothing to remember.
   *
   * Read from the chain, never from a copy: the panel is the tab's, so the
   * row IS the answer, exactly as it is for the tab's colour. The one
   * exception is a panel this window has just chosen and the row has not
   * confirmed yet — see `unconfirmedPanels`.
   */
  activeTabPanel(): TabPanel | null {
    const pane = this.activePane
    if (!pane) return null
    const tabId = this.tabIdOfPane(pane)
    if (!tabId) return null
    const pending = this.unconfirmedPanels.get(tabId)
    if (pending) return pending.panel
    const tab = this.layout.tab(tabId)
    if (!tab) {
      // THE ROW IS STILL BEING WRITTEN: this is a create in flight, not a pane
      // in no chain (that has no tab id at all — `tabIdOfPane` answered with
      // the id the renderer minted). The tab has no panel yet, and the panel
      // must not go on showing the previous tab's while it connects.
      return { view: '', collapsed: false }
    }
    return { view: tab.panelView, collapsed: tab.panelCollapsed }
  }

  /**
   * Record a panel against the tab in front (ADR-x7cvh8e1, `nocx-ouru5.1.18`).
   *
   * Fire-and-forget, and silent on failure, like every other fact the app
   * writes without being asked: nothing on screen promises it landed, and a
   * failed write costs the next visit its panel, never this one. A pane in
   * no chain (Settings) has no row to write, which is the same no-op.
   */
  setActiveTabPanel(panel: TabPanel): void {
    const pane = this.activePane
    if (pane) this.setPanePanel(pane, panel)
  }

  private setPanePanel(pane: Pane, panel: TabPanel): void {
    const tabId = this.tabIdOfPane(pane)
    if (!tabId) return
    // THE WRITE IS A ROUND TRIP, and a person can switch away and back inside
    // it. Until the chain confirms, the panel they chose is what the tab
    // shows — otherwise the row as it was a moment ago would undo a click the
    // person just made. The entry is dropped as soon as the answer agrees
    // (the store folds it in from the answer), and on a refusal, so it is a
    // log of unconfirmed writes rather than a second copy of the state.
    const seq = ++this.panelWriteSeq
    this.unconfirmedPanels.set(tabId, { panel, seq })
    // A CHOICE MADE BEFORE THE ROW EXISTS IS KEPT, NOT DROPPED. A tab that
    // was just opened has an id but no row yet (its create is in flight), and
    // a Ctrl/Cmd+B in that window is still the person's choice for THAT tab.
    // The write goes out when the chain carries the row.
    if (!this.layout.tab(tabId)) {
      this.panelsAwaitingRow.set(tabId, { panel, seq })
      return
    }
    this.sendPanelWrite(tabId, panel, seq)
  }

  /** Send one panel write and clear its pending entry when the answer agrees
   *  (or the write is refused) — but only while that write still owns it. */
  private sendPanelWrite(tabId: string, panel: TabPanel, seq: number): void {
    const stillMine = (): boolean => this.unconfirmedPanels.get(tabId)?.seq === seq
    void this.layout
      .setTabPanel(tabId, panel.view, panel.collapsed)
      .then(() => {
        // A NEWER write owns the entry now: its answer decides, not this one.
        if (!stillMine()) return
        const stored = this.layout.tab(tabId)
        if (
          stored &&
          stored.panelView === panel.view &&
          stored.panelCollapsed === panel.collapsed
        ) {
          this.unconfirmedPanels.delete(tabId)
        }
      })
      .catch(() => {
        if (stillMine()) this.unconfirmedPanels.delete(tabId)
      })
  }

  /** Send the panel choices whose tab row has just arrived. Called from the
   *  chain's own change notification, so the write leaves only once the row
   *  it names exists. */
  private flushPanelsAwaitingRow(): void {
    if (this.panelsAwaitingRow.size === 0) return
    for (const [tabId, entry] of [...this.panelsAwaitingRow]) {
      if (!this.layout.tab(tabId)) continue
      this.panelsAwaitingRow.delete(tabId)
      this.sendPanelWrite(tabId, entry.panel, entry.seq)
    }
  }

  /**
   * Ask for a new strip order.
   *
   * NOTHING MOVES HERE. The whole order is sent, the backend writes the
   * positions and answers with the tabs as stored, and the strip is redrawn
   * from that — so a refusal leaves the strip exactly where it was, with no
   * optimistic move to snap back from. That property is the bead's fourth
   * criterion and it is a consequence of where the write lands, not of a
   * rollback anybody had to remember to write.
   */
  reorderPane(draggedId: number, targetId: number, before = true): void {
    const draggedIndex = this.panes.findIndex((t) => t.id === draggedId)
    const targetIndex = this.panes.findIndex((t) => t.id === targetId)
    if (draggedIndex === -1 || targetIndex === -1) return

    if (!this.layoutAvailable) {
      // Nothing stores the order, so the strip is the only place it exists.
      const [draggedPane] = this.panes.splice(draggedIndex, 1)
      this.panes.splice(insertionIndex(draggedIndex, targetIndex, before), 0, draggedPane)
      this.tabStrip.reorder(this.panes)
      return
    }

    const draggedTab = this.layout.tabOf(this.panes[draggedIndex].wireId)
    const targetTab = this.layout.tabOf(this.panes[targetIndex].wireId)
    // A pane the chain does not hold — Settings, a file viewer — has no
    // position to change and cannot be dropped on one: nothing in the backend
    // has an opinion about where those sit.
    if (!draggedTab || !targetTab || draggedTab.id === targetTab.id) return

    // THE REQUEST NAMES THE WHOLE WORKSPACE, NOT THE STRIP.
    //
    // The ids must be a permutation of that workspace's tabs or the backend
    // refuses the whole reorder — membership never changes through a reorder.
    // Deriving the request from the panes ON SCREEN was therefore wrong the
    // moment the chain could hold a tab the renderer does not draw, which it
    // can: an ssh pane is restored into the chain and not reopened
    // (see adopt), so after one reload every reorder was refused with "not a
    // permutation" and the strip never moved. Found by the e2e gate, in
    // specs that had opened an ssh tab earlier in the run.
    //
    // So the order comes from the CACHE — every tab the workspace holds, in
    // the order they are drawn in — and the dragged one is moved to the
    // target's slot within it. A tab with no chrome keeps its place among the
    // others; it is a row the renderer cannot show, not a row that stopped
    // existing.
    const order = stripOrder(
      this.layout.tabs().filter((t) => t.workspaceId === draggedTab.workspaceId),
    ).map((t) => t.id)
    const from = order.indexOf(draggedTab.id)
    const to = order.indexOf(targetTab.id)
    if (from === -1 || to === -1) return
    order.splice(from, 1)
    order.splice(insertionIndex(from, to, before), 0, draggedTab.id)
    void this.ask(
      () => this.layout.reorder(draggedTab.workspaceId, order),
      'Could not reorder the tabs',
    )
  }

  // ── rendering what the backend says ──────────────────────────────────

  /**
   * Draw the strip from the cache: adopt rows that have no chrome, drop
   * chrome whose row is gone, apply the decoration, and put the entries in
   * the backend's order.
   *
   * Called from ONE place — the store's change notification — so every path
   * that asks for something ends up here and none of them re-implements what
   * "after that change" looks like.
   */
  private renderFromLayout(): void {
    if (!this.layoutAvailable) return
    const rows = this.layout.panes()
    // A CLEAN START draws none of what was left (nocx-yejir), and it says so
    // twice: `adopting` is false for the read that learns the rows, and
    // `notShown` names them for every render after it. Both are needed —
    // the second cannot be filled until the read has answered.
    for (const row of this.adopting ? rows : []) {
      if (this.panes.some((p) => p.wireId === row.id)) continue
      if (this.notShown.has(row.id)) continue
      this.adopt(row)
    }
    for (const pane of [...this.panes]) {
      // A pane with no row is either a view pane (Settings, a file viewer),
      // which was never in the chain, or one whose row has just gone. Only
      // the second is dropped, and the strip's own record of which is which
      // is the descriptor's surface type.
      if (rows.some((r) => r.id === pane.wireId)) continue
      // `registered` is what tells the two apart, and it is only ever set
      // once the backend has ANSWERED: a pane whose create is still in flight
      // has no row yet and must not be mistaken for one that has lost it.
      // The answered case is guarded one store down — a read that predates a
      // confirmed create is re-read rather than folded (nocx-1ebrs.56), so a
      // row that is gone here is a row the backend has really taken — and
      // this drop is the user-visible half of exactly that contract.
      if (this.registered.has(pane.wireId)) this.dropChrome(pane)
    }
    this.applyDecoration()
    this.syncStripOrder()
  }

  /**
   * Put a pane the backend holds on screen.
   *
   * A LOCAL pane TAKES BACK the session the coordinator is still running for
   * it, when there is one (adoptionFor), and starts a fresh shell when there
   * is not. Which of the two happens is a fact about the backend, not a rule
   * about restores: before the coordinator the process always died with the
   * window, so the second branch was the only one there was.
   *
   * A pane somebody typed `ssh host` inside is a LOCAL pane and its row says
   * so, so it comes back as its local session either way, and the commands
   * that ran on the far host go on saying where they ran because the entry,
   * not the pane, is what recorded it (design §7).
   *
   * AN SSH PANE takes its connection back on the same terms and otherwise
   * makes a new one to the endpoint it applies at (reopenSSH). A new one is
   * never allowed to look like a resurrection: nothing of a session that
   * ended survives it.
   */
  private adopt(row: PaneRow): void {
    if (row.kind === 'ssh') {
      this.reopenSSH(row)
      return
    }
    this.registered.add(row.id)
    // The row is what the renderer was just told about, so it exists NOW:
    // nothing to wait for, and the session names the pane immediately.
    //
    // NOT ACTIVATED: adoption draws what the backend already holds, and the
    // window's answer to "which tab is in front" is not the last row the
    // chain happened to hand over — `boot` decides that once, from the pane
    // the person was actually in.
    this.buildLocalPane(
      { paneId: row.id, registered: Promise.resolve(true), startCwd: row.cwd, restore: true },
      false,
      this.adoptionFor(row.id),
    )
  }

  /**
   * Reopen a stored connection: the session the coordinator still holds for
   * this pane, or a NEW one to the route the row says the pane applies at.
   *
   * THE SAVED CONNECTION IS READ FROM THE ROW, not derived from it
   * (nocx-oalo1.9.2, carrying nocx-yrgxc). Three cases, and each is a
   * behaviour the string match this replaced got wrong:
   *
   *  1. `profileId` names a saved connection that still exists: reopen through
   *     that exact connection, so its port, its credentials and its name come
   *     back with it. A bare IPv6 host is the case that never worked before —
   *     `::1` in the route against `[::1]` in the endpoint are one host spelled
   *     twice, and only the id survives that.
   *  2. `profileId` names a connection that is GONE: reopen the stored route
   *     with no profile. NEVER re-bind to another connection that happens to
   *     share the address — a person who deleted `prod` and made `staging` on
   *     the same host must not come back logged in as somebody they never
   *     chose.
   *  3. `profileId` is null — a hand-typed destination, or a row recorded
   *     before the column existed: use the stored route, and fall back to
   *     parsing the endpoint only when the row holds no route.
   *
   * The pane is built SYNCHRONOUSLY, in the turn the row arrives, so the row
   * is on screen before boot chooses which tab is in front.
   */
  private reopenSSH(row: PaneRow): void {
    this.registered.add(row.id)
    const endpoint = row.endpoint ?? ''
    // THE ROW'S OWN FORMAT SAYS WHAT IT MEANS (nocx-u0yy1).
    //
    // A direct-host row carries the `ssh://` prefix, which is the only way a
    // destination that names no port can be told apart from the synthetic
    // `host:22` every older direct row carries. A prefixed row reopens as the
    // destination it names and NEVER as a saved profile, even when one now
    // matches: the person opened a host, not that connection.
    //
    // An older row has neither the prefix nor a `profileId` — both arrived
    // with nocx-oalo1.9.2 — so the route beside the endpoint is what it holds,
    // and the endpoint is read only when the route does not say. An older
    // `:22` cannot say whether 22 was chosen, so it travels as no choice —
    // the destination's own configuration answers, exactly as it did when the
    // row was written. A port other than 22 WAS a choice and travels as one.
    const direct = endpoint.toLowerCase().startsWith('ssh://')
    // The one parser for `user@host:port` and `ssh://user@host:port` in this
    // codebase; an endpoint it cannot make a host out of leaves `host` empty,
    // and the open is refused for saying nothing about where to connect — the
    // honest answer to a row that does not say either. It is the FALLBACK now
    // rather than the source: the route beside it is what the pane was opened
    // at (nocx-oalo1.9.2, carrying nocx-yrgxc).
    const dest = parseQuickConnect(endpoint).options
    const saved =
      row.profileId === null ? null : this.savedProfiles.find((p) => p.id === row.profileId)
    // A row naming a connection this window no longer has is not a row
    // opened from one: the id is kept in the store so the fact is not lost,
    // but reopening it would mean inventing a profile or borrowing another
    // one's credentials. And a prefixed row is a destination the person
    // opened, so it binds no connection even when one matches now.
    const profileId = direct || !saved ? '' : saved.id
    const host = row.sshHost ?? dest.host
    const user = row.sshUser ?? dest.user
    // The route's own port when the opener stated one; otherwise the endpoint
    // by the rule above, so a saved connection keeps the port it was opened
    // at and a prefixed row keeps the one it names — never an invented 22.
    const port =
      row.sshPort ??
      (direct || profileId !== '' ? dest.port : dest.port === 22 ? undefined : dest.port)
    const profileName = saved?.name
    log.info('nocx: reopening a stored connection', {
      pane: row.id,
      endpoint,
      profileId,
      direct,
      // Named so a deleted connection is visible in the log rather than only
      // in the difference between two runs.
      recordedProfileId: row.profileId,
    })
    const pane = this.buildSSHPane(
      { paneId: row.id, registered: Promise.resolve(true) },
      { profileId, host, user, port, name: profileName, restore: true },
      // The tab is named after the endpoint when the host cannot be read,
      // and after the connection's name beside its host otherwise — exactly
      // as a connection opened by hand is named.
      connectionLabel(profileName, host) || endpoint,
      false,
      // A CONNECTION THE COORDINATOR STILL HOLDS IS TAKEN BACK, not made a
      // second time. Without this the reconnect below would open another
      // session to the same host while the first one went on running with
      // nobody attached — which is worse than the pre-coordinator behaviour
      // rather than the same as it, because there the old session was already
      // gone.
      this.adoptionFor(row.id),
    )
    void this.watchReconnect(pane, endpoint)
  }

  /**
   * A reconnect that did not come up SAYS SO, and keeps its pane.
   *
   * The pane is never replaced by a local shell: a tab that says a host and
   * runs your own machine is the worst answer available, and the second
   * worst is a `slog.Warn` nobody sees. What is left on screen is the tab,
   * its row in the chain, and the content's own account of why the session
   * did not start.
   *
   * WHAT IS NOT LEFT ON SCREEN YET is the pane's past. A content whose mount
   * failed replaces the pane's children with its notice, and the scrollback
   * the restored blocks are drawn into goes with them — so the blocks this
   * pane has are fetched into a tree nobody can see. The fix is one line in
   * terminal-content's mount catch (prepend the notice rather than replace
   * the pane), and that file belongs to nocx-8won8's worker; measured, not
   * assumed — with that one line the same pane shows both its block and its
   * reason.
   *
   * A pane that was dropped while the connect was in flight — a clean start
   * naming its rows, a tab the person closed — reports nothing: there is no
   * pane left to explain.
   */
  private async watchReconnect(pane: Pane, endpoint: string): Promise<void> {
    const content = pane.content
    if (!(content instanceof TerminalContent)) return
    if (await content.ready) return
    if (content.restoredOpenCancelled || !this.panes.includes(pane)) return
    this.reportNotReconnected(endpoint)
  }

  /**
   * Say ONCE that connections did not come back, however many there were.
   *
   * One toast per pane was the first version and it was wrong twice over: a
   * user with four ssh tabs got four warnings on every load, and in the e2e
   * gate a warning left over from an earlier spec sat beside the toast a
   * later spec was asserting on, which is a strict-mode locator resolving to
   * two elements (git-panel, three specs). A count is the honest summary, and
   * the endpoints are in the log for whoever needs them.
   *
   * The window is a turn rather than a fixed delay: connections fail at their
   * own pace, and the tab each one left on screen — with the content's own
   * account of why the session did not start — is what carries the fact
   * afterwards. This is the summary, not the record.
   */
  private reportNotReconnected(endpoint: string): void {
    log.warn('nocx: a stored connection was not reopened', { endpoint })
    // THE SCHEME IS STORAGE'S, NOT THE PERSON'S (nocx-u0yy1): a direct-host
    // row is stored as `ssh://workbox:22` so a restore can tell a chosen 22
    // from the default, and none of that belongs in "Could not reconnect to
    // …".
    const shown = endpoint.replace(/^ssh:\/\//i, '')
    this.notReconnected.add(shown || 'a host')
    if (this.notReconnectedScheduled !== null) return
    this.notReconnectedScheduled = setTimeout(() => {
      this.notReconnectedScheduled = null
      const hosts = [...this.notReconnected]
      this.notReconnected.clear()
      if (hosts.length === 0) return
      showToast({
        level: 'warning',
        message:
          hosts.length === 1
            ? t(
                'app.reconnect.failed.one',
                'Could not reconnect to {host} — its tab is still here',
                {
                  host: hosts[0],
                },
              )
            : tPlural(
                'app.reconnect.failed.many',
                hosts.length,
                '{count} connections could not be reopened — their tabs are still here',
              ),
      })
    }, 0)
  }

  /** Remove chrome without touching the chain: the row is already gone. */
  private dropChrome(pane: Pane): void {
    const index = this.panes.indexOf(pane)
    if (index === -1) return
    this.pendingDuplicateRows.delete(pane.wireId)
    if (this.pendingDuplicateActivation?.pane === pane) this.pendingDuplicateActivation = null
    const wasActive = pane === this.activePane
    this.removeFromRecent(pane.id)
    pane.close()
    pane.pane.remove()
    this.tabStrip.removePane(pane.id)
    this.panes.splice(index, 1)
    this.panesChanged()
    this.registered.delete(pane.wireId)
    if (wasActive) {
      const next = this.popRecent() ?? this.panes[0]
      if (next) void this.activate(next)
    }
  }

  /** Push each tab's stored decoration into its pane's chrome. */
  private applyDecoration(): void {
    for (const pane of this.panes) {
      const tab = this.layout.tabOf(pane.wireId)
      const colour = tab?.colour ?? null
      pane.setTabDecoration({
        name: tab?.name ?? null,
        // A colour this renderer does not know draws as none rather than as a
        // broken swatch: what is stored is the store's business.
        colour: isWorkspaceColour(colour) ? colour : null,
        pinned: tab?.pinned === true,
      })
    }
  }

  /**
   * Order the strip the way the backend's positions and pins say.
   *
   * ONLY THE CHAIN'S PANES MOVE. A pane the chain does not hold — Settings, a
   * file viewer — keeps the slot it already occupies, and the backend's order
   * is dealt into the slots that are left. Sweeping them to the end instead
   * was wrong and the e2e gate said so in four specs: opening Settings and
   * then a connection put the new tab BEFORE Settings, so "the last tab is
   * the one that just opened" stopped being true. Nothing in the backend has
   * an opinion about where a view pane sits, and a renderer that moves one on
   * the backend's behalf is inventing an opinion for it.
   */
  private syncStripOrder(): void {
    const chain = this.chainOrder()
    const fromChain: Pane[] = []
    for (const { pane, groupKey, depth } of chain) {
      pane.setStripPlacement({ groupKey, depth })
      fromChain.push(pane)
    }
    // A pane the chain does not hold yet carries no placement at all: no
    // group, no indent. It is on screen because the person opened it, and
    // nothing in the backend has an opinion about where it sits.
    const fromChainSet = new Set(fromChain)
    for (const pane of this.panes) {
      if (!fromChainSet.has(pane)) pane.setStripPlacement({ groupKey: '', depth: 0 })
      // AND WHETHER THERE IS ANYTHING TO COPY (nocx-ouru5.1.4): a pane the
      // chain holds has a directory, a connection and a row the backend can
      // seat a copy beside; a surface the window draws without storing it has
      // none of the three, so its menu offers no Duplicate. Read here rather
      // than at the menu because the answer is the chain's, and this is the
      // one place the chain is mapped onto the rows.
      pane.setDuplicable(fromChainSet.has(pane))
    }
    // A VIEW PANE BELONGS TO THE UNGROUPED RUN, and to its own place within
    // it. Opening Settings used to put it wherever it was created — the end
    // of the rail — which after the strip learnt to group meant UNDER THE
    // LAST WORKSPACE'S HEADING, reading as a member of a workspace it is not
    // in and cannot be in.
    //
    // So it is placed among the DEFAULT workspace's rows rather than after
    // every group: the ungrouped run is where a thing with no workspace
    // belongs. And within that run it keeps its order relative to the rows
    // beside it, because "the last tab is the one that just opened" is a
    // promise several specs make — a rule that swept view panes to the end of
    // the run would put Settings after the connection a person had just
    // opened.
    const chainPanes = new Set(fromChain)
    const defaultWorkspaceId = this.layout.defaultWorkspaceId()
    const grouped = chain.filter((row) => row.groupKey !== defaultWorkspaceId).map((r) => r.pane)
    const ungrouped = chain.filter((row) => row.groupKey === defaultWorkspaceId).map((r) => r.pane)
    // The ungrouped run in the order the window already has: the chain's rows
    // take the chain's order among themselves, and a view pane sits where it
    // was opened relative to them.
    const ungroupedSet = new Set(ungrouped)
    const chainQueue = [...ungrouped]
    const run: Pane[] = []
    for (const pane of this.panes) {
      if (ungroupedSet.has(pane)) {
        const next = chainQueue.shift()
        if (next) run.push(next)
      } else if (!chainPanes.has(pane)) {
        run.push(pane)
      }
    }
    this.panes.splice(0, this.panes.length, ...run, ...grouped)
    this.tabStrip.setGroupHeadings(this.groupHeadings())
    this.tabStrip.setExpandedGroup(this.expandedGroup())
    this.tabStrip.reorder(this.stripRows())
  }

  /**
   * The chain's panes, in the order and the placement the chain implies —
   * workspace by workspace, and a lineage child under its parent
   * (layout/strip-tree.ts).
   *
   * ONE ORDER FOR BOTH ORIENTATIONS, deliberately. What differs between the
   * two strips is which of these rows is DRAWN (see stripRows), never where a
   * row sits relative to another: a tab that moves when you change the strip's
   * placement setting is a tab whose position two things decide.
   *
   * The depth is the vertical strip's alone — the tree stays there (§4.3) —
   * so the horizontal strip's rows are flat.
   */
  private chainOrder(): Array<{ pane: Pane; groupKey: string; depth: number }> {
    if (!this.layoutAvailable) return []
    const flat = this.tabStrip.orientation === 'horizontal'
    const rows: Array<{ pane: Pane; groupKey: string; depth: number }> = []
    const seen = new Set<Pane>()
    for (const workspace of this.workspaceRows()) {
      for (const { tab, depth } of lineageOrder(this.layout.tabsOfWorkspace(workspace.id))) {
        for (const row of this.layout.panesOf(tab.id)) {
          const chrome = this.panes.find((p) => p.wireId === row.id)
          if (!chrome || seen.has(chrome)) continue
          seen.add(chrome)
          rows.push({ pane: chrome, groupKey: workspace.id, depth: flat ? 0 : depth })
        }
      }
    }
    return rows
  }

  /**
   * THE ROWS THE STRIP DRAWS, in the order it draws them.
   *
   * BOTH ORIENTATIONS NOW GET EVERY ROW, and that is the rework. §4.3 had the
   * horizontal strip draw the current workspace alone, on the argument that
   * the row would otherwise grow with every tab in the application. The
   * argument was right about the row and wrong about the remedy: filtering
   * made the other workspaces *unreachable except through a menu*, which is
   * the pair of complaints this change answers. Folding does the same work
   * without the cost — a workspace nobody is looking at collapses to its
   * pill, so the row grows by ONE ELEMENT per workspace instead of by every
   * tab, and the workspace is still on screen and one click away.
   *
   * Which rows are folded is the STRIP's business, not this method's: it is a
   * question about what is on screen, it changes without the chain changing,
   * and the strip is the only thing that knows its own orientation at paint
   * time. This says what exists; `setExpandedGroup` says what is unfolded.
   */
  private stripRows(): Pane[] {
    return this.panes.filter((pane) => !this.pendingDuplicateRows.has(pane.wireId))
  }

  /**
   * Every workspace there is, with the default among them.
   *
   * THE DEFAULT WORKSPACE IS PERMANENT AND ITS ROW IS LAZY. The backend
   * writes that row when something first needs it (ensureDefaultWorkspace),
   * so a read taken before then answers with no default row at all — while
   * every tab in the application is in it. The renderer must not read that as
   * "there is no default workspace": the id is on the wire and always
   * answered, so the default is drawn from the ID and never from the presence
   * of a row.
   *
   * Two things break without this, and both were found by the tests that made
   * it: the switcher offers no way back to the default, which is the one
   * thing §4.3 says the chip must never fail to do; and the vertical strip
   * draws none of the default's tabs, because they belong to a workspace it
   * is not iterating.
   */
  private workspaceRows(): readonly WorkspaceRow[] {
    const known = this.layout.workspaces()
    const id = this.layout.defaultWorkspaceId()
    if (id === '' || known.some((w) => w.id === id)) return known
    // Name it with the empty string rather than anything readable: nothing
    // renders the default's name (workspaceAxis answers null for it), and a
    // placeholder that could be rendered is a name waiting to leak.
    // No colour either, for the same reason as the name: the default renders
    // none, so there is nothing here that could leak into a pill.
    return [{ id, name: '', colour: null, position: -1 }, ...known]
  }

  // ── The workspace overview's port (nocx-edhcu) ─────────────────────────

  /**
   * What the overview reads, and the seam it reads it through.
   *
   * TWO SOURCES, AND THE SPLIT IS THE EXISTING ONE. Membership comes from the
   * chain, because the backend owns it (§4.5); what a pane is DOING comes
   * from the pane's own content, because the renderer owns render state
   * (AD-6). Neither is copied into a third place for this surface to read —
   * a snapshot assembled at open time is a view, not a store.
   *
   * A PANE IN THE CHAIN THE RENDERER NEVER DREW STILL GETS A CARD. An adopted
   * ssh row is exactly that (see `adopt`), and it is precisely the thing a
   * person opening an overview wants to be told about — so the facts fall
   * back to the row, which is all that exists for it.
   */
  overviewPort(): OverviewPort {
    return {
      snapshot: () => this.overviewSnapshot(),
      activate: (paneId) => {
        const pane = this.panes.find((p) => p.wireId === paneId)
        // `activate` already moves the window to the pane's workspace, so a
        // card in a workspace you were not in lands you there whole — there
        // is nothing extra for this to do, and doing it here would be a
        // second answer to "which workspace is in front".
        if (pane) void this.activate(pane)
      },
      focusActive: () => this.activePane?.focus(),
      switchWorkspace: (workspaceId) => this.switchWorkspace(workspaceId),
      // INTO THE COLUMN THAT WAS PRESSED, not into wherever the window is.
      // The overview shows every workspace at once, so "the current one" is
      // not what the person pointed at. Switching first is what makes the
      // create land there: `mintPane` opens into the workspace the window is
      // showing, and that is the one owner of "where does a new tab go" —
      // a second rule here would be the AD-8 shape.
      createTab: (workspaceId) => {
        this.switchWorkspace(workspaceId)
        this.newPane()
      },
      closeWorkspace: (workspaceId) => this.closeWorkspaceById(workspaceId),
      createWorkspace: () => void this.newWorkspace(),
      subscribe: (listener) => {
        const removeLayout = this.layout.onChange(listener)
        this.helperInventoryListeners.add(listener)
        return () => {
          removeLayout()
          this.helperInventoryListeners.delete(listener)
        }
      },
    }
  }

  private overviewSnapshot(): OverviewSnapshot {
    const defaultId = this.layout.defaultWorkspaceId()
    return {
      activePaneId: this.activePane?.wireId ?? null,
      workspaces: this.workspaceRows().map((w) => ({
        id: w.id,
        // NULL is what marks the default, and it is derived from the ID
        // rather than from the row's stored name — `workspaceRows` explains
        // why the default's row may not exist at all yet.
        name: w.id === defaultId ? null : w.name,
        colour: w.id === defaultId || !isWorkspaceColour(w.colour) ? null : w.colour,
        panes: this.layout.panesOfWorkspace(w.id).map((row) => this.overviewFacts(row)),
      })),
    }
  }

  /** One pane's facts, read at the moment they are asked for. */
  private overviewFacts(row: PaneRow): OverviewPaneFacts {
    const pane = this.panes.find((p) => p.wireId === row.id)
    const content = pane?.content
    const terminal = content instanceof TerminalContent ? content : null
    const live = terminal?.liveWork() ?? null
    const origin = content?.activeOrigin?.() ?? null
    const cwd = this.cwdObservationFor(content)
    const title =
      cwd.state !== 'known' &&
      origin?.kind === 'ssh' &&
      !pane?.hasProgramTitle &&
      (live?.command ?? '').trim() === ''
        ? null
        : pane?.displayTitle || null
    return {
      paneId: row.id,
      title,
      host: live?.host ?? (row.endpoint || null),
      cwd,
      process: this.processObservationFor(content),
      // No per-pane branch exists in the renderer: D10 makes the git panel
      // follow the ACTIVE tab and the session the sole owner of "which
      // repository", so a branch per card would need a second owner of that
      // question. The field is carried so the day it does exist is a
      // one-line change.
      branch: null,
      agentStatus: pane?.agentStatus ?? null,
      runningCommand: live?.command ?? null,
      failed: pane?.warning === true,
      since: terminal?.runningSince() ?? null,
      lastLine: terminal?.lastOutputLine() ?? null,
      fullScreen: terminal?.fullScreen() ?? false,
      lastBlock: terminal?.lastBlock() ?? null,
      excerpt: terminal?.excerpt() ?? [],
    }
  }

  /** What a workspace is called ON SCREEN — the axis's answer, so the rule
   *  that the default has no name has exactly one owner
   *  (layout/strip-groups.ts) and the chip, the heading and the switcher
   *  cannot disagree about it. */
  private workspaceAxis(): GroupAxis<{ groupKey: string }> {
    return workspaceAxis(
      this.workspaceRows(),
      this.layout.defaultWorkspaceId(),
      (row) => row.groupKey,
    )
  }

  private workspaceLabel(workspaceId: string): string | null {
    return this.workspaceAxis().heading(workspaceId)
  }

  /**
   * One entry per workspace, so a group draws the heading its workspace has —
   * which for the default is none, whatever else exists.
   *
   * BOTH ORIENTATIONS ARE TOLD, and that changed with the rework. The
   * horizontal strip used to be told nothing, because it showed one workspace
   * behind a chip and a heading would have said the chip's sentence twice.
   * Now a workspace is a run of tabs in that row and the heading is what
   * stands in front of the run — the same object the vertical strip writes
   * above a column, drawn as a pill instead of a caption. One axis, one set
   * of names, two shapes.
   *
   * A heading of `null` is still what makes the default workspace's tabs
   * top-level rows (§4.2): no caption in the column, and no pill in the row.
   */
  private groupHeadings(): Array<{ key: string; heading: string | null; colour: string | null }> {
    const axis = this.workspaceAxis()
    // THE COLOUR TRAVELS WITH THE HEADING because it is the same fact about
    // the same object, and because the strip must not derive it: it derived
    // one once, by hashing the id, and a colour the user chose replaced that
    // (nocx-2mipw). What is stored is passed through unjudged — the strip
    // draws an unrecognised value as no colour, the same rule tabs follow.
    return this.workspaceRows().map((w) => ({
      key: w.id,
      heading: axis.heading(w.id),
      colour: w.colour ?? null,
    }))
  }

  /**
   * WHICH WORKSPACE HAS ITS TABS OUT in the horizontal strip.
   *
   * It is `currentWorkspaceId` and not "the active pane's workspace", and the
   * difference is the whole reason the strip is told rather than deriving it:
   * the active pane can be one the chain does not hold — Settings, a file
   * viewer, a pane whose create is still in flight — and every one of those
   * has no workspace at all. Derived, opening Settings would fold away the
   * tabs the person was working in and leave the row looking emptied. This
   * value survives that, because a viewport's workspace is not a fact about
   * whichever pane happens to have focus.
   *
   * Null with no chain to draw it from: with the layout store refused there
   * are no workspaces, so there is nothing to unfold and nothing folded.
   */
  private expandedGroup(): string | null {
    if (!this.layoutAvailable) return null
    return this.currentWorkspaceId()
  }

  // ── MRU helpers ──────────────────────────────────────────────────────

  private pushRecent(id: number): void {
    this.removeFromRecent(id)
    this.recentPaneIds.push(id)
  }

  private popRecent(): Pane | undefined {
    while (this.recentPaneIds.length > 0) {
      const id = this.recentPaneIds.pop()!
      const pane = this.panes.find((t) => t.id === id)
      if (pane) return pane
    }
    return undefined
  }

  private removeFromRecent(id: number): void {
    const idx = this.recentPaneIds.indexOf(id)
    if (idx !== -1) this.recentPaneIds.splice(idx, 1)
  }

  // ── Keyboard shortcuts ───────────────────────────────────────────────

  private readonly onKeydown = (e: KeyboardEvent): void => {
    const mod = e.metaKey || e.ctrlKey
    if (!mod || e.altKey) return

    if (e.key === 't') {
      e.preventDefault()
      e.stopPropagation()
      this.onActivity?.()
      this.newPane()
      return
    }

    if (e.key === 'w') {
      e.preventDefault()
      e.stopPropagation()
      this.onActivity?.()
      this.closeActivePane()
      return
    }

    // Cmd/Ctrl+1..9 — switch to tab by visual index (all tabs).
    const keyNum = Number(e.key)
    if (Number.isInteger(keyNum) && keyNum >= 1 && keyNum <= 9 && keyNum <= this.panes.length) {
      e.preventDefault()
      e.stopPropagation()
      this.onActivity?.()
      this.activateByIndex(keyNum - 1)
    }
  }
}

/**
 * The canonical `user@host:port` an ssh pane applies at — what §5 stores as
 * the pane's endpoint.
 *
 * Canonical means every part is written even when it was defaulted, because
 * the stored value is what a restore reconnects to and "the port I did not
 * type" is not a fact anyone can look up later. The user is omitted when the
 * connection did not name one: the remote's default user is the far end's to
 * decide, and inventing one here would store a fact nobody stated.
 */
function endpointOf(host: string, user?: string, port?: number, direct = false): string {
  if (direct) {
    // A direct-host destination keeps the prefix AND keeps "no port chosen"
    // distinct from ":22" (nocx-u0yy1). The prefix is required even when a
    // port is written: a bare `workbox:22` is byte-identical to the synthetic
    // endpoint older rows carry for every destination, so a restore could not
    // tell the person's 22 from the default it invented.
    const bracketed = host.includes(':') && !host.startsWith('[') ? `[${host}]` : host
    return `ssh://${user ? `${user}@` : ''}${bracketed}${port !== undefined ? `:${port}` : ''}`
  }
  return `${user ? `${user}@` : ''}${host}:${port ?? 22}`
}

/**
 * The route a pane was opened at, stored BESIDE the endpoint (nocx-oalo1.9.2,
 * carrying nocx-yrgxc).
 *
 * The endpoint above canonicalises — it writes port 22 where nobody typed a
 * port, and a bare IPv6 host becomes `[::1]` inside it. Those two
 * normalisations are exactly what a restore cannot undo: re-deriving `host`
 * and `port` from the string turned an omitted port into a stated 22 and
 * `::1` into `[::1]`, and the saved connection that matched neither was
 * silently dropped. So the route keeps what the person gave, and a field
 * nobody stated is null rather than a default dressed up as a fact.
 *
 * An empty `profileId` is "no saved connection" (the renderer's own spelling
 * for a hand-typed destination), and the store holds null for it: the two
 * must not become one word with two meanings.
 */
function sshRouteOf(profileId: string, host: string, user?: string, port?: number): PaneRoute {
  return {
    profileId: profileId === '' ? null : profileId,
    host: host === '' ? null : host,
    port: port ?? null,
    user: user === undefined || user === '' ? null : user,
  }
}
