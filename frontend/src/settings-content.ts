// ═══════════════════════════════════════════════════════════════════════════
// SettingsContent — wraps the Solid settings component as a PaneContent.
// Thin adapter over SolidPaneContent; keeps existing public behaviour
// (focus, scrollToKey). Page owns the narrow breakpoint
// (base.css @media max-width: 640px). ExportSection is rendered as a
// child component inside SettingsComponent.
// ═══════════════════════════════════════════════════════════════════════════

import { createComponent, createEffect } from 'solid-js'
import { render } from 'solid-js/web'
import { type ProfileClient, type SSHProfile } from './profiles'
import type { VaultController } from './vault'
import { type SettingsObserver } from './settings-observer'
import { SolidPaneContent, type PaneHost } from './solid-pane-content'
import type { SurfaceType, SingletonKey } from './pane-content'
import { SettingsComponent, type SettingsComponentHandle } from './settings'
import { t } from './i18n/locale-model'
import type { AgentClient } from './agent'
import type { SnippetsStore } from './snippets/snippets-store'
import type { RolesClient } from './roles-client'
import type { HistoryStatusStore } from './history-status'
import type { CheckoutsStatusStore } from './checkouts-status'

// ── Registered surface constants (B.7) ─────────────────────────────────

export const SURFACE_SETTINGS: SurfaceType = 'nocx.settings' as SurfaceType
export const SINGLETON_SETTINGS: SingletonKey = 'nocx.settings' as SingletonKey

export interface RemoteReconnectTarget {
  id: string
  title: string
  pending: () => boolean
  run: () => void
}

// ── SettingsContent ─────────────────────────────────────────────────────

export class SettingsContent extends SolidPaneContent {
  private handleRef: { current: SettingsComponentHandle | null } = { current: null }
  private handle: SettingsComponentHandle | null = null
  /** Callback for when the user clicks Connect on a profile. */
  onConnect?: (profile: SSHProfile) => void

  constructor(
    private readonly profileClient: ProfileClient,
    private readonly observer?: SettingsObserver,
    private readonly vaultController?: VaultController,
    private readonly vaultClient?: import('./vault-client').VaultClient,
    private readonly dialogClient?: import('./dialog-client').DialogClient,
    private readonly footprintClient?: import('./footprint-client').FootprintClient,
    private readonly rolesClient?: RolesClient,
    private readonly agentClient?: AgentClient,
    private readonly snippetsStore?: SnippetsStore,
    /** Whether durable command history is running (nocx-rtg0.15). Passed
     *  through to the History section, which otherwise offers a toggle, a
     *  retention age and a two-number budget that govern nothing when the
     *  store never opened. */
    private readonly historyStatus?: HistoryStatusStore,
    /** What build this is, for the About page (nocx-8bbp). */
    private readonly aboutClient?: import('./about-client').AboutClient,
    /** The clipboard the About page's Copy diagnostics writes through. */
    private readonly clipboard?: import('./clipboard').ClipboardAccess,
    /** Why the last automatic update check failed, or null when it succeeded
     *  (nocx-1ebrs.36). The About page's visible-degrade card; absent in an
     *  embedding with no window updater, which then makes no claim. */
    private readonly updateCheckError?: import('./update-check').UpdateCheckController['error'],
    private readonly policyClient?: import('./policy-client').PolicyClient,
    /** The ONE secret picker source (nocx-3o0ed.4). Built by the composition
     *  root, not here: the Connections page place the same
     *  field the API workbench does, and a second source assembled beside
     *  main.tsx's would be the same wiring written twice — agreeing until the
     *  day one of them changed. */
    private readonly secretSource?: import('./ui/secret-picker').SecretPickerSource,
    /** What an enrolled pane is emitting (nocx-02uci), and what the window
     *  calls that pane. */
    private readonly emittingClient?: import('./emitting-client').EmittingClient,
    private readonly agentAccessClient?: import('./agent-access-client').AgentAccessClient,
    /** The guided calibration (nocx-etejh): the same pane list, and the walk
     *  that labels its frames. A second client rather than a method on the
     *  emitting one, because the two answer different questions about the
     *  same pane — one looks, the other writes a labelled set. */
    private readonly calibrationClient?: import('./calibration-client').CalibrationClient,
    /** A person's own rule for an agent (nocx-y6w66): the document that rule
     *  is, and the switch that turns detection off. Beside the calibration
     *  because whether a rule is any good is the question that page answers
     *  about the rule this one writes. */
    private readonly rulesClient?: import('./agent-rules-client').AgentRulesClient,
    /** The typing primitive (nocx-dkawo.1). It rides beside the calibration
     *  because the verdict that page draws is a claim about what nocx will do
     *  with somebody's keyboard, and a claim like that should be checkable
     *  where it is made. */
    private readonly typingClient?: import('./typing-client').TypingClient,
    private readonly paneName?: (sessionId: string) => string | null,
    /** Whether the checkout sweep can run (nocx-xn63t.1.6). Passed through
     *  to the Worktrees section, which otherwise offers a period that
     *  governs nothing when the checkout record was never wired. */
    private readonly checkoutsStatus?: CheckoutsStatusStore,
    private readonly agentRecordsClient?: import('./agent-records-client').AgentRecordsClient,
    /** Runs one update check through the shared controller, for the About
     *  page's Check for updates action (nocx-1ebrs.55). The last positional
     *  parameter: the constructor call in main.tsx passes these in order. */
    private readonly checkForUpdates?: () => Promise<
      import('./update-check').UpdateCheckOutcome | null
    >,
    private readonly restartServer?: import('./ui/connection-overlay').ConnectionRestartAction,
    private readonly remoteReconnectTargets?: () => readonly RemoteReconnectTarget[],
  ) {
    super()
  }

  renderContent(root: HTMLElement): () => void {
    return render(
      () =>
        createComponent(SettingsComponent, {
          profileClient: this.profileClient,
          vaultController: this.vaultController,
          vaultClient: this.vaultClient,
          secretSource: this.secretSource,
          dialogClient: this.dialogClient,
          footprintClient: this.footprintClient,
          agentClient: this.agentClient,
          policyClient: this.policyClient,
          emittingClient: this.emittingClient,
          agentAccessClient: this.agentAccessClient,
          agentRecordsClient: this.agentRecordsClient,
          calibrationClient: this.calibrationClient,
          rulesClient: this.rulesClient,
          typingClient: this.typingClient,
          paneName: this.paneName,
          rolesClient: this.rolesClient,
          snippetsStore: this.snippetsStore,
          historyStatus: this.historyStatus,
          checkoutsStatus: this.checkoutsStatus,
          aboutClient: this.aboutClient,
          clipboard: this.clipboard,
          updateCheckError: this.updateCheckError,
          checkForUpdates: this.checkForUpdates,
          restartServer: this.restartServer,
          remoteReconnectTargets: this.remoteReconnectTargets,
          observer: this.observer,
          onConnect: (profile: SSHProfile) => {
            this.onConnect?.(profile)
          },
          ref: this.handleRef,
        }),
      root,
    )
  }

  // ── PaneContent ───────────────────────────────────────────────────────

  async mount(target: HTMLElement, host: PaneHost, signal: AbortSignal): Promise<void> {
    if (this._disposed || this._hostElement) return
    if (signal.aborted) return

    host.setTitle(t('app.page.settings', 'Settings'))
    await super.mount(target, host, signal)
    // The tab strip carries plain records: without this effect a language
    // switch would leave the tab's own title in the old language until the
    // content republished it. Reading the locale inside the effect tracks
    // it, and setTitle reaches the strip through onDisplayChange — the same
    // shape api-content.ts uses for its pane title.
    createEffect(() => host.setTitle(t('app.page.settings', 'Settings')))
    this.handle = this.handleRef.current!
    await this.handle.ready()
    if (this.pendingNewConnection) {
      this.pendingNewConnection = false
      this.handle.newConnection()
    }
    if (this.pendingEditConnection !== null) {
      const id = this.pendingEditConnection
      this.pendingEditConnection = null
      this.handle.editConnection(id)
    }
    if (this.pendingNewSecret !== null) {
      const queued = this.pendingNewSecret
      this.pendingNewSecret = null
      this.handle.newSecret(queued.name, queued.value)
    }
    if (this.pendingPage !== null) {
      const id = this.pendingPage
      this.pendingPage = null
      this.handle.openPage(id)
    }
  }

  focus(): void {
    this.handle?.focus()
  }

  // viewportChanged is inherited from SolidPaneContent as a no-op. Page owns the
  // narrow breakpoint in CSS now (base.css @media max-width: 640px), so Settings
  // has nothing to do with the viewport and does not override it.

  // dispose() inherited from SolidPaneContent — it tears down the root
  // element and Solid root. The handle reference becomes stale naturally
  // as the component disposes.

  // ── Deep link ───────────────────────────────────────────────────────

  scrollToKey(key: string): void {
    this.handle?.scrollToKey(key)
  }

  /**
   * Open the Connections page on a blank profile.
   *
   * Queued when the tab is not mounted yet: opening Settings and asking for a
   * new connection is one user action, but the mount is a promise the caller
   * does not hold, so a straight call would be dropped exactly when the tab was
   * freshly opened — the common case.
   */
  startNewConnection(): void {
    if (this.handle) {
      this.handle.newConnection()
      return
    }
    this.pendingNewConnection = true
  }

  /**
   * Open the Connections page on a SAVED connection's editor, at its
   * host-integration field (the far helper axis's `host-settings` action).
   * Queued before mount for the same reason as startNewConnection.
   */
  editConnection(profileId: string): void {
    if (this.handle) {
      this.handle.editConnection(profileId)
      return
    }
    this.pendingEditConnection = profileId
  }

  /** Open the Secrets page with the add dialog up — the prompt's '@' picker
   *  offering to create the secret it could not find, or a value field whose
   *  lock offers to store what it is holding. Queued before mount for the
   *  same reason as startNewConnection.
   *
   *  `value` is what that field held (nocx-3o0ed.6): this page owns the only
   *  create form on the fallback path, so a value that stops here is a value
   *  the person has to fetch back by hand. A caller with none omits it and
   *  the form opens empty, which is what it always did. */
  startNewSecret(name = '', value = ''): void {
    if (this.handle) {
      this.handle.newSecret(name, value)
      return
    }
    this.pendingNewSecret = { name, value }
  }

  /** Open a component page by its registry id — the general form of the
   *  three starters above, for a caller that wants the page and nothing
   *  more ("Manage snippets…", nocx-d346). Queued before mount for the same
   *  reason they are: opening Settings and naming the page is one user
   *  action, and the mount is a promise the caller does not hold. */
  openPage(id: string): void {
    if (this.handle) {
      this.handle.openPage(id)
      return
    }
    this.pendingPage = id
  }

  private pendingNewConnection = false
  /** The saved connection whose editor a call asked for before the tab
   *  mounted — queued for the same reason as pendingNewConnection. */
  private pendingEditConnection: string | null = null
  /** The queued request's prefilled name and value, or null when nothing is
   *  queued. An object (with either field '') means "asked"; null means
   *  "nobody asked". */
  private pendingNewSecret: { name: string; value: string } | null = null
  /** The queued page id, or null when nobody asked. */
  private pendingPage: string | null = null
}
