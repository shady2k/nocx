import './style.css'
import {
  ReportHealthy,
  SetUpdateChannel,
  StopBackendForRestart,
} from '../bindings/github.com/shady2k/nocx/wailsapp'
import { Events } from '@wailsio/runtime'
import {
  decideIntegrationMethod,
  trustAndDecideIntegrationMethod,
} from './integration-method-decision'
import { render } from 'solid-js/web'
import { batch, Show, createEffect, createSignal, onCleanup, untrack } from 'solid-js'
import App from './App'
import { log } from './log'
import { mountSettingsShortcut } from './settings-shortcut'
import { t } from './i18n/locale-model'
import { bindingReachable, hasWailsWebview, installBrowserTransport } from './wails-runtime'
import { createDownloadServices } from './files/download-client'
import { installNativeFileDrop } from './files/native-drop'
import { WSClient } from './ipc'
import { createDesktopEndpointProvider } from './endpoint-desktop'
import { LayoutStore } from './layout/layout-store'
import { LayoutClient } from './layout/layout-client'
import { LOCAL_BACKEND_ID, PaneManager } from './panes'
import {
  mountSidebar,
  type SidebarHandle,
  type SidebarViewDescriptor,
  type SidebarViewStatus,
} from './sidebar'
import { createClipboardAccess, ClipboardGate } from './clipboard'
import { AboutClient } from './about-client'
import { ClipboardBannerImpl } from './banner'
import { ProfileClient, type SSHProfile } from './profiles'
import { createShellLayoutController } from './shell-layout'
import { mountCatalogSidebar } from './catalog-sidebar'
import { mountShellContextBar } from './shell-context-bar'
import { insertableSecrets, VaultClient } from './vault-client'
import type { SecretPickerSource } from './ui/secret-picker'
import { DialogClient } from './dialog-client'
import { createVaultState, createVaultSecretSource, SetupDialog, UnlockDialog } from './vault'
import { ConnectionPasswordPrompt } from './connection-password-prompt'
import { KeyPassphrasePrompt } from './key-material-input'
import type { ConnectionsPasswordRequest } from './generated/connections.passwordRequest'
import { AgentApprovalPrompt } from './agent-approval-prompt'
import type { AgentApprove } from './generated/agent.approve'
import type { AgentApprovalRequested } from './generated/agent.approvalRequested'
import type { FilesDropped } from './generated/files.dropped'
import { VaultObserver } from './vault-observer'
import { Dispatcher, RpcError, rpcRefusalCause } from './dispatcher'
import type { PortsError } from './generated/ports.error'
import { openForwardWithFallback } from './forward-retry'
import { SettingsContent, SURFACE_SETTINGS, SINGLETON_SETTINGS } from './settings-content'
import { HistoryStatusStore } from './history-status'
import { CheckoutsStatusStore } from './checkouts-status'
import { FootprintClient } from './footprint-client'
import { RolesClient } from './roles-client'
import { PolicyClient } from './policy-client'
import { recordApprovalDecision } from './agent-approval-decision'
import { createApprovalQueue } from './agent-approval-queue'
import type { AgentApprovalRetired } from './generated/agent.approvalRetired'
import { EmittingClient } from './emitting-client'
import { AgentAccessClient } from './agent-access-client'
import { AgentRecordsClient } from './agent-records-client'
import { AgentRulesClient } from './agent-rules-client'
import { CalibrationClient } from './calibration-client'
import { TypingClient } from './typing-client'
import { AgentClient } from './agent'
import { HorizontalTabStrip, VerticalTabStrip } from './tab-strip'
import { SurfaceRegistry, SURFACE_ID_SETTINGS } from './surface-registry'
import { apiSidebarAction, registerApiSurface } from './api'
import { createApiWorkbenchServices, nativePickers } from './api/api-client'
import { createUpdateCheck } from './update-check'
import { createUpdateChannelBridge } from './update-channel'
import { connectedOnce, startUpdateSchedule } from './update-schedule'
import { createUpdateController } from './update-controller'
import { shouldAnnounceUpdateStateFailure } from './update-degrade'
import {
  mountConnectionOverlay,
  type ConnectionOverlayState,
  type ConnectionRestartAction,
} from './ui/connection-overlay'
import { confirmLabels, connectionOverlayLabels } from './i18n/kit-labels'
import { showConfirm } from './ui/dialog'
import { IconButton } from './ui/icon-button'
import { CheckCircleIcon, RefreshIcon } from './ui/icons'
import * as icons from './ui/icons'
import { SettingsObserver } from './settings-observer'
import { mountClientHost } from './client-host'
import { mountWindowGeometry } from './window-geometry'
import type { ApprovalFacts } from './client-host'
import { mountSudoPasswordRequests } from './sudo-password-card'
import { mountRunCommandHandler } from './run-command'
import {
  bootstrapTheme,
  currentColorScheme,
  reconcileThemeFromGo,
} from './renderers/theme-bootstrap'
import { bootstrapLocale, reconcileLocaleFromGo } from './i18n/bootstrap'
import { bootstrapPlatform, currentPlatform } from './platform'
import {
  QuickConnectController,
  ActionsQuickConnectProvider,
  AdHocQuickConnectProvider,
  SSHQuickConnectProvider,
  SSHAliasQuickConnectProvider,
  SecretsQuickConnectProvider,
  createRemoteReconnectCommand,
  type DrillCommand,
  type QuickConnectProvider,
} from './quick-connect'
import {
  PortsPanel,
  createPortsFilter,
  createPortsFilterControl,
  createPortsPanelServices,
  createPortsPauseControl,
  portsHelperGate,
  POLL_INTERVAL_MS,
} from './ports'
import { profileRows } from './quick-connect-assembly'
import { showToast } from './ui/toast'
import { createRemoteReconnectTargets } from './remote-reconnect'
import { registerFileViewerSurface, openFileViewer } from './file-viewer'
import { registerTerminalLinks } from './terminal-links'
import type { LinkPathProbe } from './terminal-links/open'
import { createSessionHomeSource } from './where/session-home'
import { createBranchSource } from './where/branch-source'
import type { FilesStatError } from './generated/files.stat.error'
import { createUrlOpener } from './open-url'
import { createFilesView, FILES_VIEW_ID } from './files/files-view'
import { createFilesPanelServices, type FilesPanelServices } from './files/files-client'
import { uploadSurfaceFor } from './files/upload-surface'
import { uploadOperations } from './files/upload-operations'
import { downloadSurfaceFor } from './files/download-surface'
import { downloadOperations } from './files/download-operations'
import { callOperations } from './operations/call-operations'
import { installOperations } from './operations/install-operations'
import { createOperationsModel } from './operations/operations'
import { createOperationsView } from './operations/operations-view'
import { createGitView } from './git/git-view'
import { createGitPanelServices, type GitPanelServices } from './git/git-client'
import { createGitStore } from './git/git-store'
import { registerGitDiffSurface } from './git/git-diff/open-git-diff'
import type { ActiveOrigin } from './pane-content'
import {
  clampSidebarWidth,
  createSidebarWidthController,
  persistSidebarWidth,
} from './sidebar-width'
import { UIStateClient } from './uistate-client'
import { OUTPUT_WRAP_DEFAULT, OUTPUT_WRAP_KEY, applyOutputWrap } from './output-wrap'
import { applyTerminalFont, TERMINAL_FONT_KEY } from './terminal-font'
import { REASONING_EXPANDED_KEY, applyReasoningExpanded } from './reasoning-expanded'
import { applyOutputCap, OUTPUT_CAP_KEY } from './output-cap'
import { applyRestoreOnStartup, RESTORE_ON_STARTUP_KEY } from './restore-setting'
import { applyPetsSettings, PETS_ENABLED_KEY, PETS_PACK_KEY, PETS_SIZE_KEY } from './pets/setting'
import { mountWindowPet } from './pets/window-pet'
import type { TunnelOpenResult } from './generated/tunnel.open'
import {
  OpenHostKeyRequestQueue,
  type OpenHostKeyRequest,
  HelperConsentAskQueue,
  type HelperConsentAskRequest,
} from './host-key-controller'
import { HostKeyDialog, AgentApprovalDialog } from './host-key-dialog'
import { SnippetsClient } from './snippets/snippets-client'
import { SnippetsStore, type Snippet } from './snippets/snippets-store'
import { createSessionFactsProvider } from './snippets/session-facts'
import { createSnippetFireAdapter } from './snippets/fire'
import { SnippetsQuickConnectProvider } from './snippets/snippets-quick-connect'
import { mountSnippetAskDialog } from './snippets/snippet-ask-dialog'
import { NotesClient } from './notes/notes-client'
import { NotesStore } from './notes/notes-store'
import { createNotesView } from './notes/notes-view'
import { ServerPanelContent, SURFACE_SERVER_PANEL, serverPanelKey } from './server/server-panel'
import {
  SERVER_MODULES,
  serverModuleById,
  serverModuleIdOfRailId,
  serverModuleRailId,
} from './server/modules'
import { subscribeInstallProgress } from './server/install-progress'
import type { ServerpanelBootstrap } from './generated/serverpanel.bootstrap'
import type { ServerpanelDownload } from './generated/serverpanel.download'
import { savePreparedPanelDownload } from './server/panel-download'
import type { ServerpanelClose } from './generated/serverpanel.close'
import type { ServerpanelInstall } from './generated/serverpanel.install'
import type { RailItem } from './generated/uistate'
import { resolveRailLayout, visibleRailIds } from './rail-layout'
import { RailArranger, type RailCatalogEntry, type RailMenuRequest } from './rail-arranger'
import { registerNotesSurface, openNote, createAndOpenNote } from './notes'
import { isNoteChord } from './notes/chord'
import { NotifyFeedClient } from './notify/feed-client'
import { createFeedStore } from './notify/feed-store'
import { subscribeSessionFocus } from './notify/focus-request'
import { subscribeNotifyToast } from './notify/toast-bridge'
import { NotificationsPanel } from './notify/notifications-panel'
import type { NotifyCatalogue } from './generated/notify.catalogue'
import { createOverviewController } from './overview/overview-controller'
import { needsForm } from './snippets/resolve'
import { installCellDriftApi } from './scrollback/cell-drift'

const NOTIFICATIONS_CENTRE_PREFIX = 'notifications.centre.'

function hiddenNotificationKinds(values: Record<string, unknown>): ReadonlySet<string> {
  const hidden = new Set<string>()
  for (const [key, value] of Object.entries(values)) {
    if (key.startsWith(NOTIFICATIONS_CENTRE_PREFIX) && value === false) {
      hidden.add(key.slice(NOTIFICATIONS_CENTRE_PREFIX.length))
    }
  }
  return hidden
}

function main(): void {
  // The browser transport must be installed before any binding call: in the
  // dev-web and headless-e2e browsers the window.go shim carries the binding
  // methods used by this composition root. A no-op in the packaged webview.
  installBrowserTransport()

  log.info('nocx: main() called')

  // Single Solid root owns the shell. App renders the skeleton with empty
  // hosts (#tabbar, #sidebar, #panes) that imperative code
  // mounts into. Everything below is the composition root — no more DOM
  // construction, no hand-wired layout.
  // Bootstrap the theme before any render. Applies data-theme, validates
  // terminal tokens, and sets the module-level current theme so the painter
  // uses the correct palette from its first accepted frame.
  // ADR-0013 §8, §8.1; design spec §5.4.
  const appliedThemeId = bootstrapTheme()
  // Seed the locale the same way: synchronously from localStorage so the
  // first frame already speaks the person's language, with the Go snapshot
  // reconciling afterwards (design story 6).
  bootstrapLocale()
  // Publishes data-platform for the chrome that differs by host — currently the
  // macOS traffic-light reservation in the tab bar. Not awaited: the attribute
  // only adds a notch, so a frame without it is correct on every platform that
  // does not need one, and blocking first paint on an IPC round trip is not.
  const [hasNativeMenu, setHasNativeMenu] = createSignal(false)
  void bootstrapPlatform().then((platform) =>
    setHasNativeMenu(platform === 'darwin' && hasWailsWebview()),
  )
  render(() => {
    createEffect(() => {
      if (!hasNativeMenu()) return
      void Events.Emit('nocx:restart-server-label', t('processes.restart', 'Restart server')).catch(
        (err: unknown) =>
          log.warn('nocx: could not update the server restart menu label', { error: err }),
      )
      void Events.Emit(
        'nocx:processes-label',
        t('settings.page.processes.title', 'Processes'),
      ).catch((err: unknown) =>
        log.warn('nocx: could not update the Processes menu label', { error: err }),
      )
    })
    return (
      <App
        openUrl={(url) => terminalLinkUrlOpener.open(url)}
        onOpenUrlError={(error) =>
          log.warn('opening browser failed', {
            error: error instanceof Error ? error.message : String(error),
          })
        }
      />
    )
  }, document.getElementById('app')!)
  // The window's pet, over the whole shell so the tab strip's underside is
  // terrain like any block edge. One animal per window: it is an ornament of
  // the window, not of whichever pane happens to be in front.
  const petOverlay = mountWindowPet(document.getElementById('app')!)
  const bar = document.getElementById('tabbar')!
  const verticalStripHost = document.getElementById('vertical-tabstrip')!
  const panes = document.getElementById('panes')!
  const sidebarPanel = document.getElementById('sidebar')!
  const catalogSidebarHost = document.getElementById('catalog-sidebar')!
  const contextBarHost = document.getElementById('context-bar')!
  const shellLayout = createShellLayoutController()
  const [catalogProfiles, setCatalogProfiles] = createSignal<SSHProfile[]>([])
  const [activeInspectorView, setActiveInspectorView] = createSignal<string | null>(null)
  const [inspectorOpen, setInspectorOpen] = createSignal(false)
  const [contextBarVisible, setContextBarVisible] = createSignal(true)
  const [portsCountsByPane, setPortsCountsByPane] = createSignal<Record<string, number>>({})
  let lastSurfaceWasSettings = false
  let refreshCatalogProfiles: () => void = () => {}
  const syncShellState = (): void => {
    setActiveInspectorView(sidebar?.activeViewId() ?? null)
    setInspectorOpen(sidebar?.isOpen() ?? false)
    setContextBarVisible(tm?.activeSurfaceType() !== SURFACE_SETTINGS)
  }

  // The platform clipboard, before the controller that offers to write to it
  // (nocx-vh2hr.1.16): one instance for the whole window, shared with Settings.
  const clipboard = createClipboardAccess()

  // Window-owned update state outlives every connection-scoped sidebar. The
  // failed toast's "Copy details" writes through the product's clipboard and
  // quotes the running build from app.about — both injected here, because the
  // controller must not reach for a platform or a wire of its own.
  const updateController = createUpdateController({
    clipboard,
    about: () => aboutClient.load(),
    // The window's OWN build, when a retained server outlives an update — the
    // same fact About's "Window build" row draws from discovery. `windowBuild`
    // is declared further down; this is read when "Copy details" is clicked
    // (review of nocx-vh2hr.1.35, major 4).
    windowBuild: () => windowBuild(),
    // The one failure a fresh check cures (nocx-vh2hr.1.35): an offer the
    // backend no longer holds. `updateCheck` is declared further down and this
    // closure only runs on the person's click, so it is the live owner by then.
    checkAgain: () => void updateCheck.run(),
  })

  // A retained coordinator needs an explicit full restart, with its session
  // warning. Ordinary pending startup stays quiet until health is known.
  // A failed state read is a soft degrade and it must be visible in the app —
  // but only in a window where an updater can exist at all: a browser or the
  // e2e stand has none, and a warning there is noise (and one e2e spec tripped
  // over exactly that). `currentPlatform()` is the repository's own fact for
  // "is this the packaged app".
  const startupUpdateState = updateController.restore({
    onFailure: (reason) => {
      if (!shouldAnnounceUpdateStateFailure(reason, currentPlatform())) return
      showToast({
        level: 'warning',
        message: t(
          'main.updateState.unreadable',
          'nocx could not read the update state this launch — open Settings and check there if you expect a new release.',
        ),
      })
    },
  })

  const gate = new ClipboardGate()
  const banner = new ClipboardBannerImpl()

  // The desktop provider re-runs coordinator discovery for each attempt; the
  // renderer owns when to attempt and how often to retry.
  const [windowBuild, setWindowBuild] = createSignal<string>()
  const dispatcher = new Dispatcher(createDesktopEndpointProvider(setWindowBuild))
  const downloadServices = createDownloadServices(dispatcher)
  // What build this is, for the About page (nocx-8bbp). Constructed here with
  // every other client: the page is registered unconditionally, so the client
  // has to exist for it to have anything to read.
  const aboutClient = new AboutClient(dispatcher, windowBuild)
  const client = new WSClient(dispatcher)

  // The connection condition is the only startup surface that depends on the
  // socket. Mount it now, before the first attempt, so an unavailable backend
  // still leaves a populated application window.
  // Assigned once PaneManager exists, some 260 lines down. The no-op stands only
  // for the window between the two, and that window is closed by `main()` being
  // synchronous: nothing can hide the overlay before the assignment, because the
  // minimum visible time is a timer and the first `online` arrives off the socket.
  let focusActive: () => void = () => undefined
  // `connecting`, not `waiting`: nothing has been attempted yet at this point,
  // and seeding the backoff made a cold start's first frame offer Retry for an
  // attempt nobody had made.
  const [connectionState, setConnectionState] = createSignal<ConnectionOverlayState>({
    kind: 'connecting',
  })
  const [restartPending, setRestartPending] = createSignal(false)
  const [restartFailure, setRestartFailure] = createSignal<string>()
  const restartServer: ConnectionRestartAction | undefined = bindingReachable(
    'main.WailsApp.StopBackendForRestart',
  )
    ? {
        get label() {
          return t('processes.restart', 'Restart server')
        },
        get disabled() {
          return restartPending()
        },
        get feedback() {
          return restartFailure()
        },
        async run() {
          if (restartPending()) return
          setRestartPending(true)
          setRestartFailure(undefined)
          try {
            const confirmed = await showConfirm(
              t(
                'processes.restartDetail',
                'The window will reconnect automatically. Live terminal and SSH sessions will continue.',
              ),
              confirmLabels(
                t('processes.restart', 'Restart server'),
                t('ui.confirm.cancel', 'Cancel'),
              ),
            )
            if (!confirmed) return
            await StopBackendForRestart()
            dispatcher.retryNow()
          } catch (err) {
            log.warn('nocx: server restart failed', { error: err })
            const message = t(
              'processes.restartFailed',
              'Could not restart the server safely. Try reconnecting.',
            )
            setRestartFailure(message)
            showToast({ message, level: 'danger' })
          } finally {
            setRestartPending(false)
          }
        },
      }
    : undefined
  if (restartServer && hasWailsWebview()) {
    Events.On('nocx:restart-server', () => void restartServer.run())
  }
  const connectionOverlayRoot = document.createElement('div')
  document.body.append(connectionOverlayRoot)
  mountConnectionOverlay(connectionOverlayRoot, {
    state: () => connectionState(),
    onRetry: () => dispatcher.retryNow(),
    restart: restartServer,
    onHidden: () => focusActive(),
    get labels() {
      return connectionOverlayLabels()
    },
  })

  const profileClient = new ProfileClient(dispatcher)
  const vaultClient = new VaultClient(dispatcher)
  dispatcher.onConnectionStateChange((state) => {
    if (state.kind === 'waiting') {
      setConnectionState({ kind: 'waiting', nextAttemptInMs: state.backoffMs })
    } else if (state.kind === 'blocked') {
      if (state.failure.kind === 'update-restart-required') {
        void startupUpdateState.then(() => updateController.restore())
        setConnectionState({
          kind: 'blocked',
          message: t(
            'update.coordinatorBlocked.message',
            'The installed update is waiting for the nocx server to restart.',
          ),
          remedy: t(
            'update.coordinatorBlocked.remedy',
            'Close nocx, then open it again to finish the update. Open sessions may end.',
          ),
          action: {
            get label() {
              return t('update.closeNocx', 'Close nocx')
            },
            run: updateController.finishHeldUpdate,
            get disabled() {
              const current = updateController.state()
              return (
                current.kind !== 'held' &&
                !(current.kind === 'error' && current.retry?.kind === 'held')
              )
            },
          },
        })
      } else {
        setConnectionState({
          kind: 'blocked',
          message: state.failure.message,
          remedy: state.failure.remedy,
        })
      }
    } else {
      if (state.kind === 'online') setRestartFailure(undefined)
      setConnectionState({ kind: state.kind })
    }
  })
  const dialogClient = new DialogClient(dispatcher)
  const footprintClient = new FootprintClient(dispatcher)
  const rolesClient = new RolesClient(dispatcher)
  const agentClient = new AgentClient(dispatcher)
  // The UI-state document (ADR-0048): what the app remembers without being
  // asked — the sidebar's collapse, its active view, its width. Not the
  // settings registry, which holds what a user deliberately chose, and not
  // localStorage, which may not carry facts.
  const uiStateClient = new UIStateClient(dispatcher)
  // The snippet library: ONE store, read by the palette, the settings page
  // and every later surface (design §6 — no change notification on the
  // wire, a writer re-reads). Constructed with the other clients because
  // the Settings tab's factory below closes over it.
  const snippetsClient = new SnippetsClient(dispatcher)
  const snippetsStore = new SnippetsStore(snippetsClient)
  const policyClient = new PolicyClient(dispatcher)
  // What an enrolled pane is emitting, and what its rule reads on it
  // (nocx-02uci). A pull client with no state: the Settings page it feeds owns
  // the interval, and there is nothing here to close.
  const emittingClient = new EmittingClient(dispatcher)
  const agentAccessClient = new AgentAccessClient(dispatcher)
  const agentRecordsClient = new AgentRecordsClient(dispatcher)
  // The guided calibration (nocx-etejh). Stateless in the same way: the walk
  // it drives lives in the backend, keyed by the pane, so a window that goes
  // away leaves nothing half-open.
  const calibrationClient = new CalibrationClient(dispatcher)
  // A person's own rule for an agent (nocx-y6w66). Stateless like its two
  // neighbours: the documents live in files under the profile this build owns,
  // and the page that edits them owns the one read it makes.
  const rulesClient = new AgentRulesClient(dispatcher)
  // The typing primitive (nocx-dkawo.1). Stateless like its two neighbours:
  // every decision about whether a keystroke may be sent is taken in the
  // backend, on a frame it reads itself, in the instant before each write.
  const typingClient = new TypingClient(dispatcher)
  const vaultObserver = new VaultObserver(dispatcher)
  const vaultController = createVaultState(vaultClient)
  vaultObserver.start(() => {
    void vaultController.refresh()
  })

  // The no-mint-seam fallback: this surface has no create ask of its own, so
  // a store row lands on the Secrets page's create form — with the NAME AND
  // THE VALUE both filled in (nocx-3o0ed.6). It was the name alone, and a
  // person who pressed the lock over a filled field arrived at an empty one
  // and had to go back for their own text; that detour is what this epic
  // removes. The workbench path that can mint in place still does —
  // api-pane.tsx, createSecretInPlace — which is what a store row reaches
  // wherever a vault client is wired.
  const secretSource: SecretPickerSource = createVaultSecretSource({
    vaultClient,
    vaultController,
    openSecretCreate: (name, value) => openSettingsPane().startNewSecret(name, value),
    onError: (message, error) => {
      log.error('nocx: secret picker status failed', {
        message,
        error: error instanceof Error ? error.message : String(error),
      })
    },
  })

  // ── Backend-initiated unlock requests ──────────────────────────────
  // The dispatcher's onVaultSealed handles renderer-initiated calls.
  // This subscription handles the OTHER direction: the backend sends a
  // vault.unlockRequest notification when it needs the vault open (e.g.
  // to load the ContentDB key at startup). The same dialog, same code.
  let pendingBackendUnlock: string | null = null
  dispatcher.subscribe('vault.unlockRequest', (params) => {
    const p = params as { requestId: string; reason: string }
    if (!p || !p.requestId) return
    pendingBackendUnlock = p.requestId
    // The backend's reason is a verb phrase by contract (credential.Operation:
    // "answer the ask"), so it completes the prompt's title.
    // An absent one passes nothing rather than a sentence: undefined gets the
    // bare "Unlock the vault", where 'The vault is locked.' got "Unlock the
    // vault to The vault is locked." (nocx-0nhec).
    vaultController.openUnlock(p.reason || undefined)
  })

  // ── Backend-initiated connection-password asks ─────────────────────
  // Connection credentials share one dialog surface. Each request keeps its
  // own identity until answered or withdrawn, even when two tabs open together.
  const [connectionPasswordRequests, setConnectionPasswordRequests] = createSignal<
    ConnectionsPasswordRequest[]
  >([])
  const pendingConnectionPassword = () => connectionPasswordRequests()[0]
  const dismissConnectionPassword = (id: string) =>
    setConnectionPasswordRequests((requests) =>
      requests.filter(({ requestId }) => requestId !== id),
    )
  dispatcher.subscribe('connections.passwordRequest', (params) => {
    const ask = params as ConnectionsPasswordRequest
    if (!ask?.requestId) return
    if (ask.closed) {
      dismissConnectionPassword(ask.requestId)
    } else {
      setConnectionPasswordRequests((requests) => [...requests, ask])
    }
  })

  // The queue retains each exact call and phase while a previous answer is in flight.
  const approvals = createApprovalQueue()
  const activeApproval = approvals.active
  const approvalBusy = approvals.busy
  dispatcher.subscribe('agent.approvalRequested', (params) => {
    const ask = params as AgentApprovalRequested
    if ((ask?.runId || ask?.operationId) && ask.argHash) approvals.add(ask)
  })
  dispatcher.subscribe('agent.approvalRetired', (params) => {
    approvals.retire(params as AgentApprovalRetired)
  })
  const decideApproval = (approved: boolean, scope: AgentApprove['scope']) =>
    approvals.answer((ask) =>
      recordApprovalDecision(ask, approved, scope, {
        dispatcher,
        onWarning: (sentence) => showToast({ level: 'warning', message: sentence, duration: 0 }),
        onError: (message) =>
          showToast({
            level: 'danger',
            message: t('main.decision.failed', 'Could not record the decision: {message}', {
              message,
            }),
            duration: 0,
          }),
      }),
    )

  // Open-time host-key decisions share the same consent surface as
  // Connections → Test. Requests are queued because restored tabs can fail
  // concurrently; no tab may steal another tab's decision.
  const [pendingOpenHostKey, setPendingOpenHostKey] = createSignal<OpenHostKeyRequest | null>(null)
  const [openHostKeyBusy, setOpenHostKeyBusy] = createSignal(false)
  const openHostKeys = new OpenHostKeyRequestQueue((request) => setPendingOpenHostKey(request))

  // The connect-time helper ask (ADR-0068): raised on the first connect of
  // an auto connection whose fingerprint has no consent record, on the SAME
  // one-dialog surface as the host-key ask above (HostKeyDialog). A
  // separate queue because it is a separate question — a tab can hit a
  // plain host-key refusal while another hits the combined ask — but it is
  // rendered through the same component below.
  const [pendingHelperConsentAsk, setPendingHelperConsentAsk] =
    createSignal<HelperConsentAskRequest | null>(null)
  const [helperConsentAskBusy, setHelperConsentAskBusy] = createSignal(false)
  const helperConsentAsks = new HelperConsentAskQueue((request) =>
    setPendingHelperConsentAsk(request),
  )

  type AgentHostApproval = ApprovalFacts & {
    resolve: (approved: boolean) => void
  }
  const pendingAgentHostApprovals: AgentHostApproval[] = []
  const [activeAgentHostApproval, setActiveAgentHostApproval] =
    createSignal<AgentHostApproval | null>(null)
  const [agentHostApprovalBusy, setAgentHostApprovalBusy] = createSignal(false)
  const nextAgentHostApproval = () => {
    setActiveAgentHostApproval(pendingAgentHostApprovals.shift() ?? null)
  }
  const requestAgentHostApproval = (facts: ApprovalFacts): Promise<boolean> =>
    new Promise((resolve) => {
      pendingAgentHostApprovals.push({ ...facts, resolve })
      if (!untrack(() => activeAgentHostApproval())) nextAgentHostApproval()
    })
  const decideAgentHostApproval = (approved: boolean) => {
    const ask = activeAgentHostApproval()
    if (!ask || agentHostApprovalBusy()) return
    setAgentHostApprovalBusy(true)
    ask.resolve(approved)
    setActiveAgentHostApproval(null)
    setAgentHostApprovalBusy(false)
    nextAgentHostApproval()
  }

  const acceptOpenHostKey = async (request: OpenHostKeyRequest) => {
    setOpenHostKeyBusy(true)
    try {
      await profileClient.trustHostKey(request.evidence.knownHostsHost, request.evidence.key)
      openHostKeys.settleMatchingQueued(request, true)
      openHostKeys.settle(request, true)
    } catch (err) {
      showToast({
        level: 'danger',
        message: t('main.hostKey.untrusted', 'Could not trust the host key: {message}', {
          message: err instanceof Error ? err.message : String(err),
        }),
        duration: 0,
      })
    } finally {
      setOpenHostKeyBusy(false)
    }
  }

  // acceptHelperAskHostKey trusts the key half of a combined connect-time
  // ask (ADR-0069, issue (b)): its own action, independent of the method
  // choice below. Trusting does not answer the method — the request settles
  // null, the same as Cancel — because the owner reversed the earlier
  // "trust is a shared precondition" reading: the key is trusted, and the
  // open still fails this once (no method was chosen), but the NEXT connect
  // probes successfully and raises the method question alone.
  const acceptHelperAskHostKey = async (request: HelperConsentAskRequest) => {
    const hostKey = request.evidence.hostKey
    if (!hostKey) return
    setHelperConsentAskBusy(true)
    try {
      await profileClient.trustHostKey(hostKey.knownHostsHost, hostKey.key)
      helperConsentAsks.settle(request, null)
    } catch (err) {
      showToast({
        level: 'danger',
        message: t('main.hostKey.untrusted', 'Could not trust the host key: {message}', {
          message: err instanceof Error ? err.message : String(err),
        }),
        duration: 0,
      })
    } finally {
      setHelperConsentAskBusy(false)
    }
  }

  // ── Vault activity signal (nocx-eg80) ──────────────────────────────
  // Throttled: at most one call every 3 seconds. Reports user activity
  // (keyboard, mouse, UI actions) so the vault can reset its idle timer.
  // Terminal output, background jobs, and WebSocket messages do NOT fire
  // this — see the e2e test that verifies this distinction.
  let lastActivity = 0
  const ACTIVITY_THROTTLE_MS = 3000
  const reportActivity = () => {
    // The pet consumes the raw event; vault throttling is its own policy.
    petOverlay.onUserActivity()
    const now = Date.now()
    if (now - lastActivity < ACTIVITY_THROTTLE_MS) return
    lastActivity = now
    vaultClient.activity().catch(() => {
      // Fire-and-forget: a failed activity call is never actionable.
    })
  }

  document.addEventListener('keydown', reportActivity, true)
  document.addEventListener('mousedown', reportActivity, true)

  // The generated-screen invariant says no setting key appears in the frontend,
  // and it is about the SCREEN: settings.ts and settings-content.ts render from
  // declarations so a new setting costs one MustRegister* call in Go and zero
  // frontend changes. The composition root is a different thing — a CONSUMER
  // that acts on one specific setting — and a consumer has to name what it
  // consumes. So the key is named here, deliberately, and only here.
  //
  // The alternative was tried and rejected: identifying the declaration by
  // section "Interface" plus control "select" reads as key-free but is a latent
  // bug, because it silently resolves to whichever select comes first in
  // declaration order. nocx-8yg.6 (colour schemes) is already filed and would
  // add exactly such a select to Interface, at which point tab placement would
  // stop working with nothing on screen to say why.
  const PLACEMENT_KEY = 'tab.placement'
  const THEME_KEY = 'ui.theme'
  // The locale selector is a consumed setting in the same sense as the theme:
  // named here, deliberately, and only here (the comment above THEME_KEY is
  // the whole argument). The i18n module itself never names a settings key.
  const LANGUAGE_KEY = 'ui.language'
  // The update channel is one more consumed setting (nocx-1ebrs.35.1): the
  // same rule as PLACEMENT_KEY above — named here, deliberately, and only
  // here, because a consumer names what it consumes.
  const UPDATE_CHANNEL_KEY = 'update.channel'

  // The declared default, painted BEFORE the snapshot arrives: the first
  // frame must not show the opposite of what the backend is about to say.
  applyOutputWrap(OUTPUT_WRAP_DEFAULT)

  let initialSettingsRevision = 0
  const [hiddenKindIds, setHiddenKindIds] = createSignal<ReadonlySet<string>>(new Set())

  let placement: unknown = 'horizontal'
  // The sidebar and tab strip start from declared defaults so the shell can be
  // built before the first socket attempt. The backend mirror overwrites them
  // on the first online lifecycle event.
  let uiState = uiStateClient.state
  let sidebarWidth = clampSidebarWidth(uiState.sidebar.width)
  // The right rail's server arrangement (nocx-zs789). A signal because three
  // surfaces write it (the launcher's pin, a pinned button's menu, the
  // customization dialog) and two draw it; the DOCUMENT is the owner, and
  // this is the renderer's mirror of what it last answered — the same shape
  // the sidebar width controller has, and for the same reason.
  const [railModules, setRailModules] = createSignal<readonly RailItem[]>(uiState.rail?.items ?? [])
  // The arrangement's two editing surfaces report their gestures here: the
  // sidebar right-clicks, the bottom zone's Customize action opens the
  // dialog. The surfaces themselves (RailArranger) draw from these; neither
  // keeps a copy of the arrangement.
  const [railMenu, setRailMenu] = createSignal<RailMenuRequest | null>(null)
  /** The module whose tab is in front, for the rail's selected launcher. A
   *  signal because the bar is built once per connection and has to follow
   *  the tab strip without being rebuilt. */
  const [activeModule, setActiveModule] = createSignal<string | null>(null)
  const [railDialogOpen, setRailDialogOpen] = createSignal(false)
  const [displayRevision, setDisplayRevision] = createSignal(0)
  const notifyDisplayChange = () => setDisplayRevision((revision) => revision + 1)
  const tabStrip = new HorizontalTabStrip() as HorizontalTabStrip | VerticalTabStrip

  // The layout chain, which the backend owns and the renderer renders
  // (nocx-isoph.4). Constructed here, beside every other wire client, and
  // read by PaneManager on boot — before it opens anything, so a reload finds
  // the tabs it left rather than deciding what the window looks like and
  // asking afterwards.
  const layout = new LayoutStore(new LayoutClient(dispatcher))

  // Durable-history availability (nocx-rtg0.15). Started here rather than
  // inside Settings so the status is already known when the tab opens, and
  // so a degrade raised while the app runs (nocx-rtg0.10 raises through the
  // same surface) reaches a screen that is already on the section.
  //
  // Before the pane manager rather than after it (nocx-22k1c.3): the panes
  // read the same status to say what is happening to a plain tab's output,
  // and the observer refreshes it on the first connection before the first
  // terminal can report readiness.
  const historyStatusStore = new HistoryStatusStore(client)
  historyStatusStore.start()
  // The checkout sweep's own mirror (nocx-xn63t.1.6): the Worktrees
  // settings section reads it so a period that governs nothing is SEEN to
  // govern nothing.
  const checkoutsStatusStore = new CheckoutsStatusStore(client)
  checkoutsStatusStore.start()

  const tm = new PaneManager(
    bar,
    verticalStripHost,
    panes,
    client,
    clipboard,
    gate,
    banner,
    profileClient,
    tabStrip,
    layout,
    // Which tab was in front: the UI-state client is loaded on the first
    // online lifecycle event, immediately before PaneManager boots.
    uiStateClient,
  )
  focusActive = () => tm.overviewPort().focusActive()
  tm.onDisplayRevision(notifyDisplayChange)
  // A plain tab records its output and produces no blocks; the card that
  // says so reads the recording half from the store that owns it, rather
  // than deriving it a second time (nocx-22k1c.3).
  tm.outputRecording = historyStatusStore
  tm.onVaultSealed = () => vaultController.openUnlock('open this connection')
  tm.onHostKeyError = (evidence, signal) => openHostKeys.request(evidence, signal)
  tm.onHelperConsentAsk = (ask, signal) => helperConsentAsks.request(ask, signal)
  tm.onSetupVault = () => vaultController.openSetup()
  tm.onCreateSecret = (name) => openSettingsPane().startNewSecret(name)
  // -- The client host (nocx-uo1k6, design D3) -------------------------
  // The coordinator runs as a daemon with no window of its own, so the
  // native-host capabilities it cannot perform — a file picker, a browser
  // open, a desktop banner, a window raise or a process-tree approval —
  // are asked of this client and performed through the Wails bindings.
  // Mounted unconditionally: a client with no Wails runtime still answers,
  // saying so, because the coordinator must never be left waiting on a
  // client that cannot act.
  //
  // EXACTLY ONCE, and the count is the contract. `host.request` is an ask
  // that must be answered once, but the dispatcher keeps a SET of handlers
  // per method, so a second mount answers every request a second time and the
  // first resolution to land wins. There were two of these (nocx-pighx): this
  // one, and a bare one further down that passed no approval surface — so the
  // agent-tree question was answered by whichever mount was faster, and the
  // one that had to wait for a person never was.
  mountClientHost(dispatcher, undefined, undefined, requestAgentHostApproval)
  // The window half of the UI-state document (ADR-0098): the shell owns the
  // native window and the coordinator owns the document, and this renderer
  // is the only road between them. Mounted unconditionally like the client
  // host above — a client with no Wails runtime reads the saved geometry and
  // stops there, because a browser window is not the window of record. The
  // read itself waits for this client's first connection: mounted here it
  // runs before dispatcher.start(), where every call is refused.
  mountWindowGeometry(dispatcher)
  // A question refused for want of an endpoint: the toast names the
  // problem, this opens where it is fixed — Settings → Endpoints with the
  // editor already up on a blank one.
  // The composer's model chip names the model that will answer and IS the
  // way to change it (nocx-rikz5): the Roles page is where that choice is
  // made. The same idea applies here — a state
  // names the one page that repairs it — and it reuses that seam for the
  // endpoints destination rather than growing a second one.
  tm.onOpenAgentSettings = () => openSettingsPane().openPage('agent-installed')
  // The approval receipt's Manage permissions: the page that governs the
  // standing answer the line is about (nocx-2019q). The same idea again — a
  // fact on screen names the one page that manages it.
  tm.onManagePermissions = () => openSettingsPane().openPage('policy')
  // The far helper axis's `host-settings` action (ADR-727g63tr decision 2):
  // the saved connection's editor, opened on the field that decides whether
  // its host carries a helper at all.
  tm.onOpenHostSettings = (profileId) => openSettingsPane().editConnection(profileId)
  tm.onActivity = reportActivity

  // ── Backend-initiated run requests (nocx-tjppv) ─────────────────────
  // The broker's pull for the headline tool: the backend asks the renderer
  // to run a command through the same submit path a person uses, in the
  // lane session the grant permitted. The handler resolves the session to
  // the pane that owns it; a request for a session no pane holds is answered
  // failed, honestly — never a hang.
  mountRunCommandHandler(dispatcher, (sessionId) => tm.terminalContentForSession(sessionId))
  mountSudoPasswordRequests(dispatcher, (sessionId) => tm.terminalContentForSession(sessionId))

  // ── The workspace overview (nocx-edhcu) ──────────────────────────────
  // Every workspace and every pane at once, as text cards. The controller
  // installs its own ⌥⌘O listener on the document — like the other two ⌥⌘
  // surfaces, because which pane you are in is not the question it answers —
  // and the strip's head button opens the same one rather than a second.
  const overview = createOverviewController(tm.overviewPort(), {
    onOpen: () => void tm.refreshHelperSessions(),
  })
  tm.onOpenOverview = () => overview.open()

  const observer = new SettingsObserver(dispatcher)
  const [remoteTargetsRevision, setRemoteTargetsRevision] = createSignal(0)
  const updateRemoteTargets = () => setRemoteTargetsRevision((revision) => revision + 1)
  tm.onPanesChanged(updateRemoteTargets)
  const remoteReconnectTargets = createRemoteReconnectTargets({
    isOnline: () => connectionState().kind === 'online',
    targets: () => tm.remoteReconnectTargets(),
    revision: remoteTargetsRevision,
  })

  // Surface registry — surfaces declared once, every entry point resolves
  // through the registry rather than rebuilding the descriptor. (AD-8)
  const registry = new SurfaceRegistry()
  registry.register(SURFACE_ID_SETTINGS, {
    surfaceType: SURFACE_SETTINGS,
    singletonKey: SINGLETON_SETTINGS,
    factory: () => {
      const content = new SettingsContent(
        profileClient,
        observer,
        vaultController,
        vaultClient,
        dialogClient,
        footprintClient,
        rolesClient,
        agentClient,
        snippetsStore,
        historyStatusStore,
        aboutClient,
        clipboard,
        // Why the last update check failed, or null — the About page's
        // visible-degrade card (nocx-1ebrs.36).
        updateCheck.error,
        policyClient,
        // The same source the workbench takes below: one panel, one
        // fallback, one place a store row can land (nocx-3o0ed.4).
        secretSource,
        emittingClient,
        agentAccessClient,
        calibrationClient,
        rulesClient,
        typingClient,
        // The window already names every pane in its tab strip, and the
        // backend answers the emitting view with a session id and an agent
        // name. This is the one place those two meet; deriving a name inside
        // the Settings page would be a second owner of what a pane is called.
        (sessionId: string) => tm.sessionDisplayName(sessionId),
        checkoutsStatusStore,
        agentRecordsClient,
        // About's Check for updates: the SAME owner the startup check and
        // the interval run, so the button cannot check a different channel
        // than they do (nocx-1ebrs.55).
        () => updateCheck.run(),
        restartServer,
        remoteReconnectTargets,
      )
      content.onConnect = (profile) => {
        log.info('nocx: connect from Settings', { profileId: profile.id })
        // Vault preflight: if sealed, ensureBeforeSave shows UnlockDialog
        // and defers newSSHPane until after unseal.
        vaultController.ensureBeforeSave(() => {
          void tm.newSSHPane(
            profile.id,
            profile.options.host,
            profile.options.user,
            profile.options.port,
            profile.name,
          )
          return Promise.resolve()
        }, 'open this connection')
      }
      return content
    },
    descriptor: {
      restoreDescriptor: null,
      supportsAttention: false,
      // The tab resolves its default title through the catalogue on every
      // read, so a language switch re-renders the strip; the plain field
      // carries the English fallback and the restore spelling.
      defaultTitle: 'Settings',
      defaultTitleKey: 'app.page.settings',
    },
  })

  // Ports (nocx-wzc4.7): a SIDEBAR VIEW, not a tab. The owner's reference
  // (Orca's PORTS panel) sits beside the terminal so a port can be watched
  // while the command that opens it is being typed; a tab replaces the
  // terminal and cannot do that. The view follows the ACTIVE tab: the
  // target accessor below is a Solid signal fed by PaneManager's
  // onActivePaneChange, so switching SSH tabs re-scopes the panel, a local
  // tab shows this machine's listeners, and a tab with no ports scope
  // shows the no-connection state (nocx-wzc4.8).
  const rawPortsServices = createPortsPanelServices(dispatcher)
  const recordPortsCount = (
    paneId: string,
    res: Awaited<ReturnType<typeof rawPortsServices.status>>,
  ) => {
    const st = res.discovery.state
    if (st === 'available' || st === 'available-limited') {
      const count = res.discovery.listeners.length
      setPortsCountsByPane((prev) => ({ ...prev, [paneId]: count }))
    } else {
      setPortsCountsByPane((prev) => {
        if (!(paneId in prev)) return prev
        const next = { ...prev }
        delete next[paneId]
        return next
      })
    }
  }
  const portsServices = {
    ...rawPortsServices,
    async status(paneId: string) {
      const res = await rawPortsServices.status(paneId)
      recordPortsCount(paneId, res)
      return res
    },
    async sample(paneId: string) {
      const res = await rawPortsServices.sample(paneId)
      recordPortsCount(paneId, res)
      return res
    },
  }
  const [portsIsLocal, setPortsIsLocal] = createSignal(
    tm.activeTerminalContent()?.sshOptions() === null,
  )
  const [portsTargetId, setPortsTargetId] = createSignal<string | null>(tm.portsTargetId())
  // Why the target is null, when it is null because the pane walked into an
  // environment we cannot enumerate (a hand-typed ssh has no managed
  // connection, so no second exec channel) — the panel says which host
  // rather than showing this machine's listeners under its tab (nocx-695k.3).
  const [portsUnavailable, setPortsUnavailable] = createSignal<string>(tm.portsUnavailableReason())
  // The ACTIVE tab's origin for origin-following surfaces (the Files panel,
  // design §5.4): a signal fed on tab change exactly like portsTargetId —
  // PaneManager.activeOrigin() reads a plain field, so the accessor must be
  // this signal, never a direct call.
  const [activeOrigin, setActiveOrigin] = createSignal<ActiveOrigin | null>(tm.activeOrigin())
  let rescopeFiles: () => void = () => {}
  // The panel follows the TAB in front (nocx-ouru5.1.18). Assigned once the
  // sidebar exists, because the sidebar is connection-scoped and is rebuilt
  // on every connection generation; the callback reads it at call time.
  let applyActiveTabPanel: () => void = () => {}
  let sidebar: SidebarHandle | null = null
  let disposeRailArranger: (() => void) | undefined
  tm.onInspectStep = (step) => sidebar?.inspectStep(step)
  tm.onStepSourceRemoved = (elements) => sidebar?.clearInspection(elements)
  // The panel follows the TAB, not the content: applied the moment the tab
  // comes to the front, before its shell starts (ADR-x7cvh8e1; codex P2
  // round 2 — a tab that is still connecting is already the tab the person
  // is in).
  tm.onActiveTabChange = () => {
    applyActiveTabPanel()
    // The rail's launcher follows the tab strip: a module tab in front marks
    // its button, and any other tab clears it.
    setActiveModule(tm.activeServerPanelModule())
  }
  let inspectionPane = tm.activeTerminalContent()
  tm.onActivePaneChange = () => {
    updateRemoteTargets()
    const activePane = tm.activeTerminalContent()
    if (activePane !== inspectionPane) sidebar?.clearInspection()
    inspectionPane = activePane
    batch(() => {
      setPortsTargetId(tm.portsTargetId())
      setPortsIsLocal(tm.activeTerminalContent()?.sshOptions() === null)
      setPortsUnavailable(tm.portsUnavailableReason())
      setActiveOrigin(tm.activeOrigin())
      setActiveModule(tm.activeServerPanelModule())
    })
    rescopeFiles()
    // A module asked for from a tab that spoke for no session, in a window
    // that had no local terminal: this is the pane reporting the session the
    // panel is routed by, so the ask is answered now (outside this callback,
    // because opening a pane from inside a pane change is the re-entrancy
    // that makes a tab appear twice).
    const wanted = pendingModule
    if (wanted !== null) {
      const ready = tm.serverPanelTarget()
      if (ready && ready !== 'needs-local-terminal') {
        queueMicrotask(() => {
          if (pendingModule !== wanted) return
          pendingModule = null
          if (canOpenServerModule()) openServerModuleFor(wanted.moduleId, ready)
        })
      }
    }
  }
  // ── Files panel (fm-w10) and its viewer (fm-w7) ──────────────────────
  // The panel's backend surface, wrapped so the composition root owns the
  // binding lifecycle: a binding is live from the files.open that created
  // it until files.close releases it, and the viewer (FileViewerDeps)
  // asks this registry whether a binding may still be read. The wrapper
  // marks dead the moment the store releases the binding, before the wire
  // close resolves — the store issues no further reads either way, so the
  // registry and the store cannot disagree about when it died.
  const filesServices = createFilesPanelServices(dispatcher)
  const filesBindings = new Map<string, Set<(live: boolean) => void>>()
  const liveFilesBindings = new Set<string>()
  const filesServicesTracked: FilesPanelServices = {
    // Spread, then intercept: open and close are the two methods the
    // composition root must watch (the binding-liveness registry), and
    // everything else — list, read, watch, reveal, the change
    // subscription — forwards by CONSTRUCTION. Do not turn this back
    // into an enumeration: an object literal that lists the methods it
    // forwards is a seam where the next method added to FilesClient
    // disappears silently, in production only, while every test stays
    // green because the tests substitute their own services object.
    ...filesServices,
    open: async (...args: Parameters<FilesPanelServices['open']>) => {
      const res = await filesServices.open(...args)
      liveFilesBindings.add(res.bindingId)
      return res
    },
    close: async (...args: Parameters<FilesPanelServices['close']>) => {
      const [bindingId] = args
      liveFilesBindings.delete(bindingId)
      const cbs = filesBindings.get(bindingId)
      filesBindings.delete(bindingId)
      if (cbs !== undefined) for (const cb of [...cbs]) cb(false)
      return filesServices.close(...args)
    },
  }
  const onFilesBindingLiveness = (bindingId: string, cb: (live: boolean) => void): (() => void) => {
    const cbs = filesBindings.get(bindingId) ?? new Set()
    cbs.add(cb)
    filesBindings.set(bindingId, cbs)
    // Synchronous first call with the current verdict — the viewer's mount
    // decides whether to read at all from it (fm-w7).
    cb(liveFilesBindings.has(bindingId))
    return () => {
      cbs.delete(cb)
      if (cbs.size === 0) filesBindings.delete(bindingId)
    }
  }
  registerFileViewerSurface(registry, tm, {
    readFile: (params) => filesServicesTracked.read(params.bindingId, params.path, 0),
    onBindingLiveness: onFilesBindingLiveness,
  })
  // The upload surface (design §5.5), resolved from the dispatcher — the
  // SAME instance the terminal panes resolve, because a transfer has one
  // state and two stores would each mint a row for every transfer the other
  // started. Without this the panel's Upload action would be dead code.
  const uploadSurface = uploadSurfaceFor(dispatcher)
  // The download surface (nocx-9le.8.3), resolved the same way and for the
  // same reason: one store per dispatcher, because a transfer has one state.
  // Without this the panel's Download item would be dead code.
  const downloadSurface = downloadSurfaceFor(dispatcher)
  let revealFilesPath: ((path: string) => Promise<boolean>) | null = null
  let revealFilesView: () => void = () => {}
  /** THE AXIS CARD'S TWO ACTIONS, owned ONCE for both panels
   *  (connection/helper-axis-card.tsx draws the same card in Files and Git).
   *  The press names the pane its button was drawn for; the ACTIVE tab must
   *  still BE that pane, or the press is about a tab that is no longer in
   *  front and goes no further (ALX-1019) — the epoch is read inside the pane,
   *  at press time. Two copies of this check is two places to forget it. */
  const pressHelperRefresh = (paneId: string): void => {
    const content = tm.activeTerminalContent()
    if (content === null || content.backendPaneId !== paneId) {
      log.warn('nocx: a helper refresh press names a pane that is not in front', { paneId })
      return
    }
    content.pressHelperRefresh()
  }
  /** The saved connection the tab in front was opened from, read live: a
   *  saved profile has a host record whose mode can be edited, a hand-typed
   *  tab does not. The pane normalizes Quick Connect's empty id to null, so
   *  both surfaces draw the one answer (helper-axis.ts's savedProfileId). */
  const activeProfileId = (): string | null => tm.activeTerminalContent()?.savedProfileId() ?? null
  const filesView = createFilesView({
    services: filesServicesTracked,
    opener: { open: openFileViewer },
    clipboard,
    activeOrigin,
    upload: uploadSurface,
    download: downloadSurface,
    onStore: (store) => {
      revealFilesPath = (path) => store.revealPath(path)
      rescopeFiles = () => store.rescope(untrack(() => activeOrigin()))
    },
    // THE AXIS ACTIONS ARE THE SHARED CARD'S, and they are the same two the
    // Git panel draws (connection/helper-axis-card.tsx): one answer about one
    // connection, whichever panel is in front.
    onRefreshHelper: pressHelperRefresh,
    onHostSettings: (profileId) => openSettingsPane().editConnection(profileId),
    // The tab's own opening option, read live — the same accessor the Git
    // panel is handed.
    activeProfileId,
  })

  // Everything running on somebody's behalf, in one list (nocx-hbdw4). Each
  // store is read as operations rather than being the list itself, which is
  // what made download a one-line ADDITION here: it has no panel of its own,
  // it joins as a second source, and nothing in the model, the indicator or
  // the row changed to receive it.
  const callOps = callOperations(dispatcher)
  // The backend's own background work (ADR-tyekqwf3): a helper install belongs
  // to the connection, so its row arrives as a notification and not from a tab
  // — which is why the source is built here, beside the others, and before
  // dispatcher.start().
  const installOps = installOperations(dispatcher)
  const operations = createOperationsModel([
    uploadOperations(uploadSurface.store),
    downloadOperations(downloadSurface.store),
    // A person's call past two seconds is the third source. It leaves no
    // finished entry; the dispatcher announces settle and the row goes.
    callOps.source,
    // The background installation is the fourth. It, too, leaves no finished
    // entry and offers no Cancel: the connection's own axis is what stops it.
    installOps.source,
  ])
  const operationsView = createOperationsView(operations)

  // The API workbench (design §9.1): ONE pane, singleton-keyed, holding the
  // collection tree, the request form and the runs. Registered through its
  // own module rather than inline here, because the singleton key and the
  // activity-bar entry are the surface's decisions and not the shell's — the
  // file viewer and the notes surface are wired the same way.
  //
  // Two capabilities are handed in, and BOTH may be absent — absence is the
  // capability, never a stub that fails when pressed.
  //
  // The two pickers come off the ONE dialog client (AD-8): `dialog.*` needs
  // a Wails runtime and the `make dev-web` harness has none, so the workbench
  // draws a Browse control only where the picker is real.
  //
  // The collection watch comes off the ONE files client, for the same reason
  // and with a second condition. A collection is a folder on disk that a
  // `git pull` rewrites underneath the panel, and the product already answers
  // "how does a surface learn a directory changed" — `files.watch` plus
  // `files.changed`, which the Files panel above uses. So the workbench is
  // given that answer rather than a second one (nocx-19rcp). It is wired here
  // rather than inside the api client because `files.*` is another module's
  // method: the workbench declares the slice it needs, and the composition
  // root is what may know both halves.
  //
  // It is registered after the files wrapper deliberately — the wrapper is
  // the composition root's binding-liveness bookkeeping and every binding
  // this window opens goes through it.
  //
  // THIS IS THE ONE READING OF `hasWailsWebview()` ON THIS PATH, and every
  // capability below that turns on "can this build reach the Wails runtime"
  // is derived from it rather than asking again. Both pickers were asking a
  // DIFFERENT question until nocx-h9f8y — whether the client object carries
  // the method, which a class instance always does — and so were handed in
  // on builds where `dialog.*` answers -32601.
  const nativeRuntime = hasWailsWebview()
  if (nativeRuntime) installNativeFileDrop()
  const pickers = nativePickers(dialogClient, nativeRuntime)
  registerApiSurface(
    registry,
    tm,
    createApiWorkbenchServices(
      dispatcher,
      pickers.directory,
      {
        // Which local session this window can address, asked at call time —
        // PaneManager.anyLocalSession() walks the open panes, so a tab that
        // has been closed cannot be named. A latch here held the first local
        // session ever seen and outlived its tab, and `files.open` refuses a
        // session the registry no longer has open.
        localSession: () => tm.anyLocalSession(),
        // The workbench's collection CARRIER (api-client.ts CollectionWatchPort):
        // it exists so a folder rewritten on disk invalidates the tree. All
        // three are the store's own bookkeeping, never a person's click —
        // BACKGROUND, so a refusal is quiet and retried by the next sync.
        open: (sessionId, rootPath) => filesServicesTracked.open(sessionId, rootPath, 'background'),
        watch: (bindingId, paths) => filesServicesTracked.watch(bindingId, paths, 'background'),
        close: (bindingId) => filesServicesTracked.close(bindingId, 'background'),
        subscribeChanged: (handler) => filesServicesTracked.subscribeFilesChanged(handler),
        onConnect: (handler) => filesServicesTracked.onConnect(handler),
      },
      // The connections an environment may route through (§6.5). Bound HERE
      // because only the composition root may know both halves: `profiles.list`
      // is ProfileClient's, and the API workbench names a connection without
      // learning to speak that domain (AD-8). Narrowed to the two fields the
      // route needs — an id to store and a name to show.
      () =>
        profileClient
          .listProfiles()
          .then((profiles) => profiles.map((p) => ({ id: p.id, name: p.name }))),
      // And the FILE picker, off the same dialog client, for the one path
      // this surface reads rather than writes: a Postman export. It comes
      // out of the same call as the directory one because there is one
      // reason for neither to exist — no runtime to serve `dialog.*` — and
      // they still retire independently once there is one (api-client.ts).
      pickers.file,
      // The native drop, and BOTH halves of "is there one" are decided here
      // because only the composition root knows both: the Wails runtime is a
      // property of this build (wails-runtime.ts), and the open local session
      // is the pane manager's to answer.
      //
      // It reads the ONE answer taken above rather than asking again, and the
      // workbench derives the rest from what it was handed (api-pane.tsx,
      // `nativeWindow`). Handed nothing, the ask is not without a drop:
      // outside the webview a drop is a DOM event carrying the BYTES, and
      // `api.import.postman` takes the document as well as a path (spec §1a).
      // What this port selects is which of the two routes a gesture travels,
      // never whether the ask has one.
      //
      // Bound off the ONE upload surface's services rather than a second
      // subscription to files.dropped: two subscribers to one notification
      // is two owners of when it has been handled, and the terminal pane's
      // subscriber is already the other one. They do not collide because
      // each filters on its own `target` (files.dropped's contract).
      nativeRuntime
        ? {
            session: () => tm.anyLocalSession(),
            subscribe: (handler: (p: FilesDropped) => void) =>
              uploadSurface.services.subscribeDropped(handler),
          }
        : undefined,
      secretSource,
      () => vaultClient.inventory().then((inventory) => insertableSecrets(inventory.entries)),
      () => openSettingsPane().openPage('secrets'),
      // Minting, bound HERE for the same reason as the inventory above: the
      // vault client is the composition root's, and the workbench mints a
      // secret without learning to speak that domain (AD-8, nocx-7mfwb).
      {
        list: () =>
          vaultClient.inventory().then((inventory) => insertableSecrets(inventory.entries)),
        createSecret: (params) => vaultClient.createSecret(params),
      },
    ),
  )

  // ── Git panel (design §5.4) and its diff surface (worker G) ───────────
  // The panel's backend surface, wrapped so the composition root owns the
  // binding-liveness registry the diff surface reads: a binding is live
  // from the git.open that created it until git.close releases it, and a
  // session close is marked dead by the git.changed notification — no
  // close crosses the seam on that path, so the notification is the only
  // writer (worker G's GitDiffDeps.onBindingLiveness).
  const gitServices = createGitPanelServices(dispatcher)
  const gitBindings = new Map<string, Set<(live: boolean) => void>>()
  const liveGitBindings = new Set<string>()
  const gitServicesTracked: GitPanelServices = {
    // Spread, then intercept: open and close are the two methods the
    // composition root must watch (the binding-liveness registry), and
    // everything else forwards by CONSTRUCTION — the same rule as the
    // files wrapper above.
    ...gitServices,
    open: async (sessionId, cwd) => {
      const res = await gitServices.open(sessionId, cwd)
      if (res.state === 'ok' && res.bindingId !== undefined) {
        liveGitBindings.add(res.bindingId)
      }
      return res
    },
    close: async (bindingId) => {
      liveGitBindings.delete(bindingId)
      const cbs = gitBindings.get(bindingId)
      gitBindings.delete(bindingId)
      if (cbs !== undefined) for (const cb of [...cbs]) cb(false)
      return gitServices.close(bindingId)
    },
  }
  const onGitBindingLiveness = (bindingId: string, cb: (live: boolean) => void): (() => void) => {
    const cbs = gitBindings.get(bindingId) ?? new Set()
    cbs.add(cb)
    gitBindings.set(bindingId, cbs)
    // Synchronous first call with the current verdict — the diff content's
    // mount decides whether to read at all from it.
    cb(liveGitBindings.has(bindingId))
    return () => {
      cbs.delete(cb)
      if (cbs.size === 0) gitBindings.delete(bindingId)
    }
  }
  gitServices.subscribeGitChanged((p) => {
    liveGitBindings.delete(p.bindingId)
    const cbs = gitBindings.get(p.bindingId)
    gitBindings.delete(p.bindingId)
    if (cbs !== undefined) for (const cb of [...cbs]) cb(false)
  })
  // The store is the panel's and the diff surface's shared state: the
  // surface's Reload offer (onDiffStale) is fed by the store's poll.
  const gitStore = createGitStore(gitServicesTracked)
  registerGitDiffSurface(registry, tm, {
    diff: (params) => gitServices.diff(params.bindingId, params.path, params.side, params.maxBytes),
    onBindingLiveness: onGitBindingLiveness,
    onDiffStale: (bindingId, path, side, cb) => gitStore.onDiffStale(bindingId, path, side, cb),
  })

  // ── Clickable paths and urls in terminal output (nocx-8yg.8) ─────────
  //
  // Registered here, once, and before `openInitialPane` — every terminal
  // pane asks this module for the shared opener when it mounts, so a pane
  // built before the registration would simply have no links and nothing
  // would say why.
  //
  // The dependencies are the ones already standing: the URL seam that owns
  // "open a link" for the whole app (open-url.ts, AD-8), the SAME tracked
  // files services the Files panel and the viewer use — so a link click and
  // a panel click share one binding-liveness registry rather than each
  // keeping its own view of whether a session is still there — and the
  // viewer surface itself.
  const terminalLinkUrlOpener = createUrlOpener({ openUrl: (url) => gitServices.openUrl(url) })
  const pathProbeFromError = (error: unknown): LinkPathProbe => {
    const data =
      error instanceof RpcError && typeof error.data === 'object' && error.data !== null
        ? (error.data as Partial<FilesStatError>)
        : undefined
    if (data?.reason === 'not-found') return { kind: 'absent' }
    if (data?.reason === 'permission-denied') {
      return { kind: 'unknown', reason: 'permission-denied' }
    }
    return { kind: 'unknown', reason: data?.reason === 'unavailable' ? 'unavailable' : 'other' }
  }
  const pathKind = async (bindingId: string, path: string): Promise<LinkPathProbe> => {
    if (path === '/') return { kind: 'directory' }
    try {
      const result = await filesServicesTracked.stat(bindingId, path)
      if (result.kind === 'dir') return { kind: 'directory' }
      if (result.kind === 'regular') return { kind: 'file' }
      return { kind: 'unknown', reason: 'other' }
    } catch (error) {
      return pathProbeFromError(error)
    }
  }
  // The session-home source (nocx-9bpeq.13, where/session-home.ts): one
  // files.open binding per session, shared by the link opener and — once
  // nocx-9bpeq.16 wires it in — the prompt line, so the two never mint two
  // bindings for one session.
  const sessionHome = createSessionHomeSource({
    // BACKGROUND: the pane's prompt line asks for its home because the shell
    // reported a cwd, never because somebody pressed anything. A refusal here
    // is retried by the next verified cwd, and must never become a sentence
    // over the person's work (ADR-8eej3e66 stage 1).
    openBinding: (sessionId, rootPath) =>
      filesServicesTracked.open(sessionId, rootPath, 'background'),
    onBindingLiveness: onFilesBindingLiveness,
  })
  registerTerminalLinks({
    openUrl: (url) => terminalLinkUrlOpener.open(url),
    pathKind,
    openDirectory: async (path) => {
      const reveal = revealFilesPath
      if (reveal === null) return false
      rescopeFiles()
      revealFilesView()
      return reveal(path)
    },
    openViewer: (target) => openFileViewer(target),
    notify: (message) => showToast({ message, level: 'warning' }),
    sessionHome,
  })
  // nocx-9bpeq.16 wires the two sources into the prompt line: the ONE
  // session-home instance above (so a session's home is opened once, no
  // matter which pane or the link opener asks first), and a branch-source
  // FACTORY — never a shared instance, because a branch source is
  // per-pane (where/branch-source.ts's own header comment) — bound to the
  // same tracked git open/close the panel's own binding-liveness registry
  // already watches, so an ambient branch read participates in it too.
  tm.sessionHome = sessionHome
  // The branch source is the prompt line's ambient decoration: it asks when a
  // command settles, on its own account. BACKGROUND for both calls, so a
  // refusal is the panel's silence and the next settle asks again.
  tm.createBranchSource = () =>
    createBranchSource({
      open: (sessionId, cwd) => gitServicesTracked.open(sessionId, cwd, 'background'),
      close: (bindingId) => gitServicesTracked.close(bindingId, 'background'),
    })
  createEffect(() => {
    const origin = activeOrigin()
    const visible = contextBarVisible()
    untrack(() => {
      gitStore.rescope(origin)
      gitStore.setVisible(visible)
    })
  })
  const gitView = createGitView({
    shellOwnsStatus: true,
    services: gitServicesTracked,
    store: gitStore,
    activeOrigin,
    // The axis action is the active pane's press — the same one the Files
    // panel's card gets (see pressHelperRefresh, whose guard is the authority
    // on whether the tab named is still in front).
    onRefreshHelper: pressHelperRefresh,
    onHostSettings: (profileId) => openSettingsPane().editConnection(profileId),
    activeProfileId,
  })

  // ── Snippets: the palette (design §10.1) ─────────────────────────────
  // The palette is the keyboard surface that answers when there is no
  // command editor; the fire adapter is where the design's fire-time rules
  // live. Both read the one store built above.
  // The pane's facts are read AT FIRE TIME, never when the palette opened
  // (design §8, bead nocx-jj77): the provider reads the ACTIVE pane on
  // every call, so a tab switch between choosing a snippet and confirming
  // targets the pane in front (design §9.5).
  const snippetFacts = createSessionFactsProvider(
    {
      paneFacts: () => {
        const content = tm.activeTerminalContent()
        if (content === null) return null
        const env = content.snippetEnv()
        if (env === null) return null
        return {
          cwd: env.cwd,
          host: env.host,
          user: env.user,
          // The git panel's live binding for the active origin — the only
          // owner of a binding; the provider never invents an id to ask
          // with (session-facts.ts).
          gitBindingId: gitStore.binding()?.bindingId ?? null,
        }
      },
    },
    { status: (bindingId) => gitServices.status(bindingId) },
  )
  const snippetFire = createSnippetFireAdapter({
    facts: () => snippetFacts.facts(),
    activeInsert: () => {
      const content = tm.activeTerminalContent()
      return content === null ? null : { insertSnippet: (t) => content.insertSnippet(t) }
    },
    clipboard: { writeText: (text) => clipboard.writeText(text) },
  })
  // Where the keyboard goes after a snippet lands: back to the pane it was
  // fired into. TerminalContent decides which half owns it — the command
  // editor when it is visible, the grid otherwise — so this asks the pane
  // rather than choosing (AD-8).
  function returnKeyboardToThePane(): void {
    tm.activeTerminalContent()?.focus()
  }

  // Snippets ride the quick-connect palette — the surface the server list,
  // the command palette and the secret picker already are. The provider is
  // registered with the others below; this reference is what the chord, the
  // strip's menu and the completion dropdown all fire through, so there is
  // ONE accept path (AD-8).
  const snippetsProvider = new SnippetsQuickConnectProvider({
    store: snippetsStore,
    fire: snippetFire,
    // A refusal is a TOAST now, and the reason the spec gave for putting it
    // back on the palette has expired (design §11). That reason was that the
    // surface the refusal is about is still there — true while the palette
    // carried the only way out, which was "copy this instead". The way out
    // lives on every row now (nocx-8rtr.2), so the sentence has nothing left
    // to be anchored to, and Toast is the kit's one notification affordance
    // (ui/README.md).
    onRefused: (message) => showToast({ message, level: 'danger' }),
    onCopied: (title) =>
      showToast({ message: t('main.copied', 'Copied "{title}" to the clipboard.', { title }) }),
    onManage: () => openSettingsPane().openPage('snippets'),
    // A body with parameter fields: the palette closes and the form asks
    // for all of them at once (owner review — a step that filters a list
    // cannot also be where a value is typed).
    onAsk: (snippet, destination) => snippetAsk.ask(snippet, destination),
    onDelivered: returnKeyboardToThePane,
  })
  // The form the fields are answered in. It reports its own refusals, so a
  // person who mistyped an answer sees why beside what they typed.
  const snippetAsk = mountSnippetAskDialog(document.body, {
    fire: (snippet, answers, destination) =>
      snippetsProvider.fireReporting(snippet, answers, destination),
    onDelivered: returnKeyboardToThePane,
  })
  /**
   * Open (or focus) the Settings tab and hand back the instance that is
   * actually on screen.
   *
   * `openPane` deduplicates on the singleton key, so when Settings is already
   * open the content just built is discarded and the live instance is the
   * existing tab's. Talking to the one we built would have addressed a surface
   * nobody can see — silently, and only on the second invocation.
   */
  function openSettingsPane(): SettingsContent {
    const { content, descriptor } = registry.build(SURFACE_ID_SETTINGS)
    const live = tm.openPane(content, descriptor).content
    if (!(live instanceof SettingsContent)) {
      throw new Error('nocx: the Settings singleton is not a SettingsContent')
    }
    return live
  }
  if (hasWailsWebview()) {
    Events.On('nocx:open-processes', () => openSettingsPane().openPage('processes'))
  }

  // The sidebar width controller (nocx-qmcu): the single owner of the
  // panel's width between the drag handle, the settings observer and the
  // persistence seam. Created here at the composition root because all
  // three consume it — the bootstrap value above, the observer below, and
  // mountSidebar, which binds the kit ResizeHandle to it.
  /** Record a new server arrangement and write the document. The value is
   *  applied optimistically — a pin is a person's gesture and must be visible
   *  before a round trip — and a failed write says so instead of silently
   *  reverting what is on screen (the same seam the panel width uses). */
  const saveRailLayout = (next: readonly RailItem[]): void => {
    setRailModules(next)
    void uiStateClient.save({ rail: { items: next.map((entry) => ({ ...entry })) } }).catch(() => {
      showToast({
        level: 'warning',
        message: t(
          'rail.server.saveFailed',
          'Could not save the rail arrangement — it will not survive a restart',
        ),
      })
    })
  }

  const sidebarWidthCtrl = createSidebarWidthController(sidebarPanel, sidebarWidth, (width) => {
    // The persistence seam (persistSidebarWidth): fire-and-forget, and a
    // failed write surfaces a warning instead of reverting the width or
    // wedging the handle — the value stays applied, and the next commit
    // retries. `save` is a method, hence the closure.
    persistSidebarWidth(
      (px) => uiStateClient.save({ sidebar: { width: px } }),
      (message) => showToast({ level: 'warning', message }),
      width,
    )
  })

  // Live application through SettingsObserver: when any setting
  // changes, refetch the snapshot and act on relevant keys.
  observer.setRevision(initialSettingsRevision)
  observer.start(() => {
    void (async () => {
      try {
        const snap = await profileClient.getSnapshot()
        observer.setRevision(snap.revision)
        // Replace the complete projection atomically. FeedStore reads this
        // same signal, so a settings batch cannot expose a partial hidden set.
        setHiddenKindIds(hiddenNotificationKinds(snap.values))
        const next = snap.values[PLACEMENT_KEY] ?? 'horizontal'
        if (next !== placement) {
          placement = next
          const newStrip = next === 'vertical' ? new VerticalTabStrip() : new HorizontalTabStrip()
          wireQuickConnect(newStrip)
          tm.replaceStrip(newStrip)
        }
        // Theme setting changed — reconcile against Go's value (ADR-0013 §8.1).
        reconcileThemeFromGo(snap.values[THEME_KEY] as string | undefined)
        // The language changed — every surface reading t() re-renders through
        // the locale signal, with no restart and no reload.
        reconcileLocaleFromGo(snap.values[LANGUAGE_KEY] as string | undefined)
        // The update channel changed — apply it to the window and look at
        // the channel the person just chose, rather than making them wait
        // up to 24 hours for the interval to notice (nocx-1ebrs.35.1).
        const nextChannel = snap.values[UPDATE_CHANNEL_KEY]
        // The bridge remembers the channel the store last confirmed, so this
        // re-checks only on a real change — a nightly-preset install would
        // otherwise fire one spurious check on its first unrelated settings
        // change.
        if (
          typeof nextChannel === 'string' &&
          nextChannel &&
          nextChannel !== updateChannelBridge.last()
        ) {
          void updateCheck.run()
        }
        // The wrap default is live: flipping it repaints every block nobody
        // has overridden, in place, with no restart and no reflow of the
        // blocks that carry their own answer.
        applyOutputWrap(snap.values[OUTPUT_WRAP_KEY])
        void applyTerminalFont(snap.values[TERMINAL_FONT_KEY])
        // Live in the same sense: flipping it opens or shuts the thinking
        // notes ALREADY on screen, so the setting is never contradicted by
        // the answers a person is looking at.
        applyReasoningExpanded(snap.values[REASONING_EXPANDED_KEY])
        // The cap is live too: a block frozen after the change is captured
        // under the new number, and blocks already stored keep what they got.
        applyOutputCap(snap.values[OUTPUT_CAP_KEY])
        // Live, and it has to be: switching the pet off, resizing it or
        // choosing another animal is done by somebody looking at the pane
        // while they do it. Reading these only at boot left every open pane
        // with the pet it started with and the settings page insisting
        // otherwise.
        applyPetsSettings(
          snap.values[PETS_ENABLED_KEY],
          snap.values[PETS_SIZE_KEY],
          snap.values[PETS_PACK_KEY],
        )
        // The sidebar width is deliberately absent from this loop now. It
        // is not a setting, so no settings revision can carry it, and one
        // window is the only thing that changes it — re-reading it here
        // would be the app telling itself what it just did (ADR-0048 §7).
      } catch {
        // Silently ignore — a settings fetch failure is not actionable here.
      }
    })()
  })
  // App-shell sidebar (nocx-82l9.6) — VS Code-style activity bar plus a
  // collapsible panel.  Views and actions are two separate zones:
  //
  // - Top zone: views (Ports is the first real one, nocx-wzc4.7; Explorer,
  //   Git, and Servers are future beads).
  // - Bottom zone: global actions (currently only the Settings gear).
  //
  // Connections has been removed from the activity bar — it is not a view
  // and not an action (see .internal/specs §2.4).  It is now a Settings
  // sub-page reachable from the Settings rail.
  // Pause is a HEADER action, not body chrome (nocx-wzc4.9): one shared
  // controller feeds both the header toggle and the panel's status merges,
  // so the two can never disagree about the backend's flag.
  const portsPause = createPortsPauseControl()
  createEffect(() => {
    const paneId = portsTargetId()
    if (
      paneId === null ||
      !contextBarVisible() ||
      (inspectorOpen() && activeInspectorView() === 'ports') ||
      portsPause.paused() ||
      portsHelperGate(paneId, activeOrigin()) !== null
    )
      return

    let disposed = false
    let pending = false
    const sample = async () => {
      if (pending) return
      pending = true
      try {
        const result = await rawPortsServices.sample(paneId)
        if (!disposed) recordPortsCount(paneId, result)
      } catch {
        // A disconnected helper is retried on the next eligible tick.
      } finally {
        pending = false
      }
    }
    void sample()
    const timer = setInterval(() => void sample(), POLL_INTERVAL_MS)
    onCleanup(() => {
      disposed = true
      clearInterval(timer)
    })
  })
  // The filter is a HEADER-LEVEL slot too (nocx-708q.3), for the same
  // reason Pause is: one control shared between the shell's pinned row and
  // the panel, so the field and the rows read one signal. In the body it
  // scrolled away with the list it narrows.
  const portsFilter = createPortsFilterControl()
  const PORTS_VIEW: SidebarViewDescriptor = {
    id: 'ports',
    title: () => t('app.page.ports', 'Ports'),
    icon: 'PlugIcon',
    filter: createPortsFilter(portsFilter),
    // Refresh, not Pause (nocx-wzc4.11). One sample costs ~12ms, so there is
    // nothing to protect a host from; what a user actually wants is to ask
    // again after starting something.
    // THE HEADER ASKS NOTHING WHILE THE GATE IS CLOSED (ALX-1852). A pressed
    // Refresh is a `ports.sample`, and this view sends no `ports.*` at all
    // until the connection's helper serves — so the action is absent from the
    // DOM rather than disabled, the same way a panel that cannot act draws no
    // control (D14). The gate is the one `portsHelperGate` answer the body
    // reads, so header and body cannot disagree about whether a tab may ask.
    actions: () => (
      <Show when={portsHelperGate(portsTargetId(), activeOrigin()) === null}>
        <IconButton
          data-testid="ports-refresh"
          size="sm"
          ariaLabel={t('app.ports.refresh', 'Refresh ports')}
          title={t('app.ports.refresh', 'Refresh ports')}
          disabled={portsTargetId() === null}
          onClick={() => {
            const paneId = portsTargetId()
            if (paneId !== null) void portsServices.sample(paneId).catch(() => {})
          }}
        >
          <RefreshIcon />
        </IconButton>
      </Show>
    ),
    // The view receives the shell's view props: visible gates sampling,
    // activePortsPaneId re-scopes the panel to the tab in front.
    view: (props) => (
      <PortsPanel
        paneId={props.activePortsPaneId}
        isLocal={portsIsLocal}
        savedProfileId={() => (props.activePortsPaneId() === null ? null : activeProfileId())}
        // The axis, through the same two seams Files and Git are handed
        // (connection/helper-axis-card.tsx): the origin is a reactive
        // accessor, and the card's actions are the composition root's one
        // pair, whose press-time guard is pressHelperRefresh's.
        activeOrigin={activeOrigin}
        onRefreshHelper={pressHelperRefresh}
        onHostSettings={(profileId) => openSettingsPane().editConnection(profileId)}
        onOpenAsConnection={(host, user) => tm.openAsConnection(host, user)}
        unavailableIn={portsUnavailable}
        services={portsServices}
        visible={props.visible}
        pause={portsPause}
        filter={portsFilter}
      />
    ),
    order: 0,
  }
  // ── Notes (nocx-z56hq) ───────────────────────────────────────────────
  // One store, every notes surface reads it. The panel FINDS a note and the
  // tab writes it; the chord skips the panel entirely, which is the whole
  // point of the feature (design §6.3).
  const notesStore = new NotesStore(new NotesClient(dispatcher))
  registerNotesSurface(tm, notesStore)
  // The descriptor is `createNotesView`, beside the Files, Git and
  // Operations ones, rather than a literal here (nocx-708q.3): the header
  // action, the pinned filter and the body all read one store, and a
  // descriptor that lives with its panel is a descriptor a test can mount.
  const notesView = createNotesView({
    store: notesStore,
    onOpen: (id) => openNote(id, ''),
    onCreate: () => void createAndOpenNote(),
  })

  // ── Notifications (nocx-p0xhg) ───────────────────────────────────────
  // The store is created HERE, at the composition root, because two surfaces
  // consume it: the panel body and the activity-bar badge. Creating it inside
  // the view would leave the badge with nothing to read until the panel was
  // first opened — a bell that only starts counting once you look at it.
  const [catalogue, setCatalogue] = createSignal<NotifyCatalogue | null>(null)
  let catalogueRequest: Promise<void> | null = null
  const readCatalogue = (): Promise<void> => {
    if (catalogueRequest) return catalogueRequest
    const request: Promise<void> = dispatcher
      .call<NotifyCatalogue>('notify.catalogue', {})
      .then((next) => {
        setCatalogue(next)
      })
      .catch(() => {
        // Keep the last successful vocabulary. Before the first success the
        // panel's readable fallback names unknown wire kinds.
      })
      .finally(() => {
        catalogueRequest = null
      })
    catalogueRequest = request
    return request
  }
  dispatcher.onConnect(() => {
    void readCatalogue()
  })

  const sessionNameOf = (backendId: string, sessionId: string): string | null => {
    // PaneManager owns these mutable display fields. The signal makes Solid
    // re-run this lookup when a pane reports a title/decoration change.
    displayRevision()
    const pane = tm.findBySession(backendId, sessionId)
    return pane?.displayTitle || null
  }

  const feedStore = createFeedStore(
    new NotifyFeedClient(dispatcher),
    dispatcher,
    () => hiddenKindIds(),
    (kind) => catalogue()?.kinds.find((entry) => entry.kind === kind)?.id ?? kind,
  )
  // The two backend-initiated halves of the same pipeline, wired HERE for the
  // same reason the store is: both need something only the composition root
  // holds — the pane manager for one, and for the other nothing at all beyond
  // being installed before the first push can arrive.
  //
  // A banner clicked while nocx was in the background asks for the pane
  // holding a session (nocx-jiwq.1). Resolution is the RENDERER's and it is
  // the same lookup the panel's row activation uses above — one answer to
  // "which tab holds this session", not two. The backend id is this backend:
  // the push carries a session id and nothing else, because the socket it
  // arrived on is what says which machine it is about.
  subscribeSessionFocus(dispatcher, (sessionId) => {
    const pane = tm.findBySession(LOCAL_BACKEND_ID, sessionId)
    if (pane) void tm.activate(pane)
  })
  // And the toast sink's other end (nocx-c6ef): the router decided a toast
  // was the destination, and this presents it with the kit's own toast.
  subscribeNotifyToast(dispatcher)
  const NOTIFICATIONS_VIEW: SidebarViewDescriptor = {
    id: 'notifications',
    title: () => t('app.page.notifications', 'Notifications'),
    icon: 'BellIcon',
    // Read by the ACTIVITY BAR while the panel is elsewhere. Quiet where there
    // is nothing to show (nocx-708q.1): at zero the bar renders no badge
    // element at all, not a grey nought.
    //
    // `kind: 'unread'` is what stops the bar's accessible name reading
    // "Notifications — 3 running". Progress is null and always will be: a
    // notification is not a thing with a fraction done, and null is how the
    // bar knows not to draw a bar at all.
    status: (): SidebarViewStatus => ({
      count: feedStore.unreadCount(),
      kind: 'unread',
      progress: null,
    }),
    actions: () => (
      <IconButton
        data-testid="notifications-mark-read"
        size="sm"
        ariaLabel={t('app.markAllRead.aria', 'Mark all notifications read')}
        title={t('app.markAllRead', 'Mark all read')}
        disabled={feedStore.unreadCount() === 0}
        onClick={() => feedStore.markRead()}
      >
        <CheckCircleIcon />
      </IconButton>
    ),
    view: () => (
      <NotificationsPanel
        store={feedStore}
        catalogue={catalogue}
        sessionNameOf={sessionNameOf}
        // Resolution is the RENDERER's: it already owns session -> tab, and
        // the backend cannot do it at all (Attribution.Tab is a WebSocket
        // connection id). Focusing a tab does NOT mark anything read — that
        // is the deliberate act on the header action above, and the two are
        // different facts.
        onActivate={(backendId, sessionId) => {
          const pane = tm.findBySession(backendId, sessionId)
          if (pane) void tm.activate(pane)
        }}
        canActivate={(backendId, sessionId) => tm.findBySession(backendId, sessionId) !== undefined}
        // A row's inertness is a fact about the TAB, and this panel stays
        // mounted while the sidebar is collapsed, so it outlives the tabs it
        // is about. Without this the answer above was read once, as the row
        // was built — which for a session.ended row is the moment its own tab
        // is closing (nocx-bu8fl).
        subscribe={(listener) => tm.onPanesChanged(listener)}
      />
    ),
    // Last in the bar, after Operations (3) — see OPERATIONS_VIEW_ORDER for
    // why these are distinct numbers rather than three views all claiming 2.
    order: 4,
  }

  const sidebarViews = [
    filesView,
    PORTS_VIEW,
    gitView,
    notesView,
    operationsView,
    NOTIFICATIONS_VIEW,
  ].sort((a, b) => a.order - b.order)
  if (sidebarViews[0]?.id !== FILES_VIEW_ID) {
    throw new Error('nocx: Files must be the first activity-bar view')
  }
  // ── The panel follows the tab in front (ADR-x7cvh8e1) ────────────────
  //
  // Restoration owns the complete pair, including an explicitly empty view.
  // Startup seeds only an unchosen panel (ADR-5yepvh9j).
  mountCatalogSidebar(catalogSidebarHost, {
    layout: shellLayout,
    profiles: () => catalogProfiles(),
    onOpenProfile: (profile) => {
      void vaultController.ensureBeforeSave(() => {
        tm.newSSHPane(
          profile.id,
          profile.options.host,
          profile.options.user,
          profile.options.port,
          profile.name,
        )
        return Promise.resolve()
      }, 'open this connection')
    },
    onManageConnections: () => {
      openSettingsPane().openPage('connections')
    },
  })

  const gitContextLabel = (): string | null => {
    const origin = activeOrigin()
    const storeOrigin = gitStore.origin()
    if (!origin || !storeOrigin) return null
    if (
      origin.sessionId !== storeOrigin.sessionId ||
      origin.kind !== storeOrigin.kind ||
      origin.cwd !== storeOrigin.cwd ||
      origin.cwdVerified !== storeOrigin.cwdVerified
    ) {
      return null
    }
    const st = gitStore.status()
    if (!st) return null
    const branch = st.detached ? 'HEAD' : st.branch || 'HEAD'
    const count = st.staged.length + st.unstaged.length
    const base = t('contextBar.git', 'Git')
    return count > 0 ? `${base}: ${branch} · ${count}` : `${base}: ${branch}`
  }

  mountShellContextBar(contextBarHost, {
    visible: () => contextBarVisible(),
    activeInspectorView: () => activeInspectorView(),
    gitLabel: gitContextLabel,
    portsCount: () => {
      const pid = portsTargetId()
      if (pid === null) return null
      return portsCountsByPane()[pid] ?? null
    },
    onToggleInspector: (viewId) => {
      sidebar?.toggleView(viewId)
    },
    onOpenVault: () => {
      if (vaultController.status()?.state === 'unsealed') {
        openSettingsPane().openPage('secrets')
      } else {
        vaultController.openUnlock('use its secrets')
      }
    },
    onOpenServices: () => openServerModule('services'),
    onOpenApi: () => {
      apiSidebarAction().onActivate()
    },
  })

  refreshCatalogProfiles = (): void => {
    void profileClient
      .listProfiles()
      .then((list) => setCatalogProfiles(list))
      .catch(() => {
        // Keep prior list on transient disconnect.
      })
  }
  tm.onPanesChanged(() => {
    const isSettings = tm.activeSurfaceType() === SURFACE_SETTINGS
    if (lastSurfaceWasSettings && !isSettings) refreshCatalogProfiles()
    lastSurfaceWasSettings = isSettings
    syncShellState()
  })

  applyActiveTabPanel = () => {
    const isSettings = tm.activeSurfaceType() === SURFACE_SETTINGS
    if (lastSurfaceWasSettings && !isSettings) refreshCatalogProfiles()
    lastSurfaceWasSettings = isSettings
    const panel = tm.activeTabPanel()
    if (panel === null) {
      // View panes have no tab row. Settings collapses the panel; viewers
      // opened from it keep the list the person was using.
      if (isSettings) sidebar?.showPanel(null)
      syncShellState()
      return
    }
    sidebar?.showPanel(panel)
    syncShellState()
  }
  // The top zone's catalogue (nocx-y5jx1): every element the zone can
  // name — the built-in side panels in registry order, then the server
  // modules — with the kind each one is, which is what the customization
  // dialog's type labels say. This array's order IS the untouched default.
  const railCatalogue: RailCatalogEntry[] = [
    ...sidebarViews.map((view) => ({
      id: view.id,
      kind: 'panel' as const,
      title: view.title,
      icon: view.icon,
    })),
    ...SERVER_MODULES.map((module) => ({
      // The arrangement's key, not the module id: three modules share their
      // id with a built-in panel, and one list needs one key per element
      // (serverModuleRailId).
      id: serverModuleRailId(module.id),
      kind: 'module' as const,
      title: module.title,
      icon: module.icon,
    })),
  ]
  // The menu, inspector shortcuts, and customization share the same layout.
  const railResolved = () =>
    resolveRailLayout(
      railModules(),
      railCatalogue.map((entry) => entry.id),
    )
  const visiblePanelIds = () => visibleRailIds(railResolved())

  const mountConnectedSidebar = (): void => {
    // Connection-scoped clients disappear with the socket.
    sidebar = mountSidebar(
      null,
      sidebarPanel,
      sidebarViews,
      /* actions */ [
        apiSidebarAction(),
        // The rail's Customize action, between API and Settings: the fixed
        // floor keeps its shape (the arrangement may hide top-zone elements,
        // never its own way back — nocx-y5jx1).
        {
          id: 'rail-customize',
          title: () => t('rail.customize', 'Customize rail…'),
          icon: 'SlidersHorizontalIcon',
          onActivate: () => {
            setRailDialogOpen(true)
          },
        },
        {
          id: 'settings',
          title: () => t('app.page.settings', 'Settings'),
          icon: 'SettingsIcon',
          onActivate: () => {
            log.info('nocx: opening Settings tab')
            openSettingsPane()
          },
        },
      ],
      // THE PANEL IS THE TAB'S (ADR-x7cvh8e1, nocx-ouru5.1.18). The sidebar shows whatever
      // panel the tab in front remembers, and a change is written to that
      // tab's layout row — never to a window-wide value, which would be a
      // second owner of the same fact.
      {
        panel: tm.activeTabPanel(),
        save: (panel) => tm.setActiveTabPanel(panel),
      },
      /* eslint-disable solid/reactivity -- mountSidebar consumes these
         accessors reactively (SidebarViewProps.activePortsPaneId and
         .activeOrigin, fed with the ports target and the Files origin, plus
         the settings-mode accessor below); the reads happen inside the
         views' tracked scopes, and the gate cannot see across the
         function boundary. */
      () => portsTargetId(),
      () => activeOrigin(),
      sidebarWidthCtrl,
      {
        title: () => t('app.update.available', 'Update available'),
        icon: 'ArrowDownIcon',
        level: () => {
          switch (updateController.state().kind) {
            case 'error':
              return 'error'
            case 'held':
              return 'warning'
            case 'pending':
              return 'ok'
            default:
              return 'neutral'
          }
        },
        available: () => updateController.state().kind !== 'hidden',
        onActivate: updateController.showOffer,
      },
      // The top zone's arrangement (nocx-y5jx1): drawn from the UI-state
      // document, edited in place through the context menu and the dialog,
      // and written back to the document whole. A module launcher opens the
      // module's tab for the host the ACTIVE terminal speaks for — or for
      // this machine, when no terminal is in front and no SSH session
      // answers.
      {
        visibleIds: visiblePanelIds,
        extra: (id) => {
          const moduleId = serverModuleIdOfRailId(id)
          const module = moduleId ? serverModuleById(moduleId) : undefined
          return module
            ? { title: module.title, icon: module.icon, moduleId: module.id }
            : undefined
        },
        onOpenModule: (id) => {
          const moduleId = serverModuleIdOfRailId(id)
          if (moduleId) openServerModule(moduleId)
        },
        activeModuleId: () => {
          const moduleId = activeModule()
          return moduleId === null ? null : serverModuleRailId(moduleId)
        },
        onContext: (event, id) => {
          setRailMenu({
            x: event.clientX,
            y: event.clientY,
            anchor: event.currentTarget as HTMLElement,
            id,
          })
        },
      },
      {
        isPinned: () => shellLayout.inspectorPinned(),
        onTogglePin: () => shellLayout.toggleInspectorPinned(),
        onStateChange: (next) => {
          setInspectorOpen(next.open)
          setActiveInspectorView(next.activeViewId)
        },
      },
    )
    syncShellState()

    const arrangerHost = document.createElement('div')
    document.body.append(arrangerHost)
    const unmountArranger = render(
      () => (
        <RailArranger
          menu={railMenu()}
          onCloseMenu={() => setRailMenu(null)}
          dialogOpen={railDialogOpen()}
          onDialogChange={setRailDialogOpen}
          layout={railResolved()}
          onLayoutChange={saveRailLayout}
          catalogue={railCatalogue}
        />
      ),
      arrangerHost,
    )
    disposeRailArranger = () => {
      unmountArranger()
      arrangerHost.remove()
    }
  }

  /** A module asked for from a tab that speaks for no session and a window
   *  that has no local terminal: the panel is opened the moment that
   *  terminal reports its session. One at a time — a second click replaces
   *  the ask rather than opening two.
   *
   *  Why a terminal at all: `serverpanel.bootstrap` takes a SESSION, and the
   *  coordinator resolves the host and the helper connection from it. A
   *  session-less bootstrap would be a protocol change this card does not
   *  make, so the app does what the person would have had to do — opens a
   *  local terminal — and opens the module behind it. */
  let pendingModule: { moduleId: string } | null = null

  const notifyServerModuleOffline = (): void => {
    showToast({
      level: 'info',
      message: t(
        'rail.server.offline.toast',
        'The nocx backend is disconnected. Try opening the panel after it reconnects.',
      ),
    })
  }

  const canOpenServerModule = (): boolean => {
    if (dispatcher.connected) return true
    notifyServerModuleOffline()
    return false
  }

  const openServerModule = (moduleId: string): void => {
    pendingModule = null
    if (!canOpenServerModule()) return

    const target = tm.serverPanelTarget()
    if (target === null) {
      showToast({
        level: 'info',
        message: t(
          'rail.server.connecting.toast',
          'Try opening the panel again when the terminal is ready.',
        ),
      })
      return
    }
    if (target === 'needs-local-terminal') {
      // No local terminal in this window: the app opens one (its ordinary
      // New tab) and comes back here when that pane has a session.
      pendingModule = { moduleId }
      tm.newPane()
      return
    }
    openServerModuleFor(moduleId, target)
  }

  const closeServerPanelFrame = (url: string): void => {
    void dispatcher.call<ServerpanelClose>('serverpanel.close', { url }).catch(() => {
      showToast({
        level: 'warning',
        duration: 0,
        message: t('serverPanel.closeFailed', 'Could not confirm that the panel frame closed'),
        actions: [
          {
            label: t('serverPanel.retryClose', 'Retry closing'),
            onClick: () => closeServerPanelFrame(url),
          },
        ],
      })
    })
  }

  const openServerModuleFor = (
    moduleId: string,
    target: Exclude<ReturnType<typeof tm.serverPanelTarget>, 'needs-local-terminal' | null>,
  ): void => {
    const moduleTitle = serverModuleById(moduleId)?.title() ?? moduleId
    const ordinal = target.ordinal > 0 ? ` (${target.ordinal})` : ''
    tm.openPane(
      new ServerPanelContent(
        target.sessionId,
        target.host,
        target.machine,
        target.kind,
        moduleId,
        target.ordinal,
        () => tm.returnToPanelTerminal(target.paneId),
        () =>
          dispatcher.call<ServerpanelBootstrap>('serverpanel.bootstrap', {
            sessionId: target.sessionId,
            module: moduleId,
            // THEME IS A LAUNCH PARAMETER (ALX-3496). The launcher hands it to
            // the child before the first frame, so the panel's document paints
            // in nocx's scheme rather than flashing its own default. Read at
            // call time, not captured: a reload after a theme switch must
            // launch into the theme the window is in now. The scheme, not the
            // id — the panel's document knows two colours, and this module is
            // where a theme's row says which one it is.
            theme: currentColorScheme(),
          }),
        // The install rides the tab's own context: cancelling it (or closing
        // the tab) aborts the download, and the answer arrives in the panel
        // that asked rather than in a surface nobody is looking at.
        //
        // Its progress is subscribed for exactly the life of the request, and
        // ONLY for this attempt: the id travels with the request and comes back
        // on every frame, because the socket is the window's and two of its tabs
        // can both be looking at a download (ALX-3512). The subscription is
        // closed the moment the answer lands, and a retry asks under a new id, so
        // a frame the cancelled attempt left in flight reaches nobody.
        (signal, installId, report) => {
          const unsubscribe = subscribeInstallProgress(dispatcher, installId, report)
          return dispatcher
            .call<ServerpanelInstall>('serverpanel.install', { installId }, signal)
            .finally(unsubscribe)
        },
        closeServerPanelFrame,
        (url, ticket, signal) =>
          savePreparedPanelDownload(
            (action) =>
              dispatcher.call<ServerpanelDownload>('serverpanel.download', {
                action,
                url,
                ticket,
                sessionId: target.sessionId,
              }),
            signal,
            (transferId) => downloadServices.cancel(transferId),
          ),
        {
          list: () => snippetsClient.list(),
          update: async (id, title, body) => {
            const saved = await snippetsClient.update(id, title, body)
            void snippetsStore.refresh()
            return saved
          },
        },
        target.kind === 'ssh'
          ? (tm.terminalContentForSession(target.sessionId)?.panelLifetime() ?? AbortSignal.abort())
          : undefined,
      ),
      {
        surfaceType: SURFACE_SERVER_PANEL,
        singletonKey: serverPanelKey(target.kind, target.sessionId, moduleId),
        // Server layout cannot yet restore surface tabs; ALX-3108 adds that contract.
        restoreDescriptor: null,
        supportsAttention: false,
        // The panel republishes its own name through `setTitle` on every
        // locale switch (the tab strip carries a plain record), so this is
        // the pre-mount fallback only — one shape of the same words, never a
        // second answer.
        defaultTitle: `${moduleTitle} · ${target.host}${ordinal}`,
      },
    )
  }

  // From main: a directory link reveals the Files view (nocx-tsqfx). Bound
  // once, but reading `sidebar` at call time rather than capturing it — the
  // sidebar is now destroyed and rebuilt on every connection generation, so a
  // captured handle would be the previous connection's, and while offline
  // there is no sidebar to reveal anything in.
  revealFilesView = () => sidebar?.revealView(FILES_VIEW_ID)

  mountSettingsShortcut(openSettingsPane)

  // ── Quick-connect picker (nocx-imkb.7) ──────────────────────────────
  // Both the initial tab strip AND replacement strips (via replaceStrip)
  // need onQuickConnect wired — the helper ensures no strip is missed.

  const qcContainer = document.createElement('div')
  document.body.append(qcContainer)

  // The manager's own method, not a lambda re-listing its arguments: the
  // lambda that used to be here spelled three of them and silently dropped
  // the profile's port, so every pane opened from the palette stored `:22`
  // and could not be matched back to its profile on restore (nocx-xhm9e).
  const sshProvider = new SSHQuickConnectProvider(profileClient, tm.newSSHPane.bind(tm))
  // "Forward a port" (nocx-4t37): a command that needs a target drills in
  // INSIDE the palette — server, then port — instead of dead-ending or
  // opening a second dialog. The forward is the same tunnel.open the ports
  // panel drives; only the owner label differs (no owning tab, so the scope
  // names the palette).
  const openForward = async (
    profileId: string,
    destination: string,
    port: number,
  ): Promise<void> => {
    const call = <T,>(method: string, params: unknown): Promise<T> =>
      dispatcher.call<T>(method, params)
    const announce = (rec: TunnelOpenResult): void => {
      showToast({
        level: 'success',
        message: t('main.forward.started', 'Forwarding {destination} on {host}:{port}', {
          destination: rec.destination,
          host: rec.actualBind.host,
          port: rec.actualBind.port,
        }),
      })
    }
    const open = (bindPort: number): Promise<TunnelOpenResult> =>
      call<TunnelOpenResult>('tunnel.open', {
        profileId,
        port: bindPort,
        destination,
        scope: `palette:${profileId}`,
      })
    try {
      // A taken local port is the wire's typed `address-in-use` cause; the
      // same one retry the Ports panel makes lives in forward-retry.ts.
      announce(await openForwardWithFallback(open, port))
    } catch (e) {
      showToast({ level: 'danger', message: e instanceof Error ? e.message : String(e) })
    }
  }

  const forwardPortCommand: DrillCommand = {
    id: '__forward_port__',
    label: t('app.forwardPort', 'Forward a port'),
    detail: 'Expose one of the server\u2019s ports on this machine',
    steps: [
      {
        name: 'server',
        fetch: async () => {
          // Saved profiles only: a forward is profile-owned (tunnel.open
          // resolves the profile's config and dials its own connection), so
          // an alias, which has no profile, cannot be a forward target.
          const profiles = await profileClient.listProfiles()
          return profileRows(profiles).map((p) => ({
            id: p.id,
            label: p.label,
            detail: p.detail,
          }))
        },
      },
      {
        name: 'port',
        fetch: async (selections) => {
          const server = selections[0]
          const paneId = tm.portsPaneForProfile(server.item.id)
          const st =
            paneId === null
              ? null
              : await portsServices.sample(paneId).catch((err: unknown) => {
                  if (rpcRefusalCause<PortsError['reason']>(err) === 'unknown-pane') return null
                  throw err
                })
          if (st === null) {
            return [
              {
                id: '__no_ports_pane__',
                label: t('ports.noConnection.title', 'No active connection'),
                detail: t('ports.forward.openTab', 'Open this server in a tab to list its ports'),
                system: true,
              },
            ]
          }
          if (st.discovery.state === 'available' || st.discovery.state === 'available-limited') {
            if (st.discovery.listeners.length === 0) {
              return [
                {
                  id: '__no_listeners__',
                  label: t('app.noListeningPorts', 'No listening ports'),
                  detail: 'This server has nothing listening right now',
                  system: true,
                },
              ]
            }
            return st.discovery.listeners.map((l) => {
              const wildcard = l.address === '0.0.0.0' || l.address === '::' || l.address === ''
              const destination =
                wildcard && st.host !== '' ? `${st.host}:${l.port}` : `${l.address}:${l.port}`
              const process =
                l.process.evidence === 'known' ? ` — ${l.process.name} (pid ${l.process.pid})` : ''
              return {
                id: `__fwd_port:${l.port}`,
                label: `:${l.port}`,
                detail: `${destination}${process}`,
                value: destination,
              }
            })
          }
          // Typed condition — never an empty list: a degraded source and an
          // empty source are different facts.
          return [
            {
              id: `__ports_${st.discovery.state}__`,
              label: t('main.ports.label', 'Ports: {state}', { state: st.discovery.state }),
              detail:
                st.discovery.classification ||
                st.discovery.stderr ||
                'No sample yet — open this server in a tab, then try again',
              system: true,
            },
          ]
        },
      },
    ],
    run: (selections) => {
      const server = selections[0]
      const portChoice = selections[1]
      const destination = portChoice.item.value ?? ''
      const localPort = Number(portChoice.item.label.replace(/^:/, '')) || 0
      void openForward(server.item.id, destination, localPort)
    },
  }

  const remoteReconnectCommand = createRemoteReconnectCommand(remoteReconnectTargets)

  const qcProviders: QuickConnectProvider[] = [
    new ActionsQuickConnectProvider(
      () => tm.newPane(),
      () => openSettingsPane().startNewConnection(),
      forwardPortCommand,
      restartServer
        ? {
            id: '__restart_server__',
            kind: 'command',
            get label() {
              return restartServer.label
            },
            run: () => void restartServer.run(),
          }
        : undefined,
      () =>
        remoteReconnectTargets().length > 0
          ? [
              {
                id: remoteReconnectCommand.id,
                kind: 'command',
                label: remoteReconnectCommand.label,
                detail: remoteReconnectCommand.detail,
                drill: remoteReconnectCommand,
                run: () => {},
              },
            ]
          : [],
    ),
    sshProvider,
    // Snippets: one kind set of its own (the 'snippets' variant), so its
    // Enter — which types a saved phrase into the pane in front — can never
    // sit in the server list or the command palette.
    snippetsProvider,
    // The alias row opens the ALIAS and carries the config's user/port only
    // as a snapshot for "Save as connection": sending them as overrides is
    // what put a stale value ahead of the alias's own config (nocx-u0yy1).
    new SSHAliasQuickConnectProvider(profileClient, (alias, snapshot) =>
      tm.newSSHPane('', alias, undefined, undefined, undefined, snapshot),
    ),
    // Free-form fallback: "Connect to <host>" when the typed query matches
    // neither a saved profile nor an alias. Same host path as aliases — the
    // dialog only reaches it after every real match missed.
    new AdHocQuickConnectProvider((host, user, port) => tm.newSSHPane('', host, user, port)),
    // The vault half (nocx-fk32). It contributes only to the 'secrets'
    // variant — the dialog admits one kind set per variant — so these rows
    // never appear in the server list or the palette.
    new SecretsQuickConnectProvider({
      status: () => vaultClient.status(),
      inventory: async () => ({
        entries: insertableSecrets((await vaultClient.inventory()).entries),
      }),
      insert: (name) => void insertSecretIntoActivePane(name),
      // The create dialog is the vault's own, and it is the SAME one the
      // prompt's '@' picker opens (nocx-fk32.1): a secret needs a name and a
      // value, and neither picker is where a value gets typed.
      create: (name) => openSettingsPane().startNewSecret(name),
      // The vault layer owns both prompts (nocx-fk32.3); the picker only
      // says which one this state calls for.
      requestUnseal: () => vaultController.openUnlock('use its secrets'),
      requestSetup: () => vaultController.openSetup(),
    }),
  ]

  /** Insert a saved secret where the user is typing in the pane in front
   *  (nocx-fk32). The pane decides WHAT is inserted by asking who owns
   *  input — the reference into the editor's draft, the resolved value into
   *  the pty — because only there is the answer known. This composition
   *  root only routes the name and reports the outcome, and the outcome
   *  needs reporting: a password prompt echoes nothing, so an insert the
   *  user cannot see is an insert they will do twice. */
  async function insertSecretIntoActivePane(name: string): Promise<void> {
    const content = tm.activeTerminalContent()
    if (content === null) {
      showToast({
        message: t('app.secret.openTerminalHead', 'Open a terminal to insert a secret into'),
        level: 'warning',
      })
      return
    }
    try {
      const where = await content.insertSecret(name)
      // The newline goes with the value (fc189136), so the toast reports a
      // completed send rather than asking for the keystroke that is no
      // longer needed. It still has to say something: a password prompt
      // echoes nothing, and an answer the user cannot see is an answer they
      // will give twice.
      if (where === 'value')
        showToast({ message: t('app.secret.sent', 'Secret sent — the prompt echoes nothing') })
      else if (where === 'unavailable')
        showToast({
          message: '"' + name + '" ' + t('app.secret.insertFailedTail', 'could not be inserted'),
          level: 'danger',
        })
    } catch (err) {
      log.warn('nocx: inserting a secret failed', { error: err })
      showToast({
        message: '"' + name + '" ' + t('app.secret.insertFailedTail', 'could not be inserted'),
        level: 'danger',
      })
    }
  }

  const qc = new QuickConnectController()
  qc.mount(qcContainer, qcProviders)

  // Firing a snippet somebody already chose — the ONE path every surface
  // that is not the palette's own list goes through: the toolbar menu's
  // rows and the completion dropdown's acceptance both land here, and the
  // palette owns what happens next (the ask form, the refusal sentences,
  // the focus return). A second copy of any of that is a second owner of
  // one behaviour (AD-8).
  function fireSnippet(snippet: Snippet): void {
    // One path for every surface that hands over a chosen snippet (the
    // completion dropdown today): a body that asks for values opens the
    // form; a plain one fires.
    if (needsForm(snippet.body)) {
      snippetAsk.ask(snippet, 'input')
      return
    }
    void snippetsProvider.fire(snippet, new Map())
  }
  function fireSnippetById(id: string): void {
    const state = snippetsStore.state()
    if (state.kind !== 'ready') return
    const snippet = state.snippets.find((s) => s.id === id)
    if (snippet === undefined) return
    fireSnippet(snippet)
  }

  // The completion dropdown's snippet rows (design §10.2): the library the
  // provider reads and the acceptance it delegates. Set on the PaneManager,
  // so every pane built afterwards carries them.
  tm.snippets = {
    snippets: () => {
      const state = snippetsStore.state()
      return state.kind === 'ready' ? state.snippets : []
    },
    // Asked on a keystroke, so it must not BE a wire call per keystroke —
    // the store fires one read for an unread library and no more.
    ensureLoaded: () => snippetsStore.ensureLoaded(),
  }
  tm.onSnippetAccepted = (id) => fireSnippetById(id)

  function wireQuickConnect(strip: typeof tabStrip) {
    strip.onQuickConnect = () => qc.show()
    strip.onInsertSecret = () => qc.showSecrets()
    // The snippets action (design §10.3): the library without knowing the
    // chord — the SAME palette the chord opens, exactly as the key icon
    // beside it opens the secret list. Wired here, in the helper every
    // strip construction and replacement goes through: a callback set only
    // on the first strip works until the orientation changes and then
    // silently stops.
    strip.onSnippets = () => qc.showSnippets()
    // "New note" (design §6.3): the SAME path as ⌥⌘N below, so the store
    // makes the note before a tab exists over it and the failure says why.
    // A chord is only a shortcut once you know it exists — until then this
    // row is the whole feature, which is why it is wired here beside the
    // other three rather than left to the panel a person has to find first.
    strip.onNewNote = () => void createAndOpenNote()
  }
  wireQuickConnect(tabStrip)

  tabStrip.setShellControls({
    leftOpen: () => shellLayout.catalogOpen(),
    onToggleLeft: () => {
      const next = !shellLayout.catalogOpen()
      shellLayout.setCatalogOpen(next)
      if (next) refreshCatalogProfiles()
    },
    panelItems: () => {
      const global = [NOTIFICATIONS_VIEW, operationsView, notesView]
      const visible = new Set(visiblePanelIds())
      const hasOrigin = !!activeOrigin()
      const globalViews = global.filter((view) => visible.has(view.id))
      const contextViews = hasOrigin
        ? sidebarViews.filter((view) => !global.includes(view) && visible.has(view.id))
        : []
      return [...globalViews, ...contextViews]
        .map((view, index) => {
          const count = view.status?.()?.count ?? 0
          const title = view.title()
          return {
            id: view.id,
            icon: icons[view.icon],
            separatorBefore: globalViews.length > 0 && index === globalViews.length,
            label: count > 0 ? `${title} · ${count}` : title,
            onSelect: () => sidebar?.revealView(view.id),
          }
        })
        .concat(
          hasOrigin && visible.has(serverModuleRailId('services'))
            ? [
                {
                  id: 'services',
                  icon: icons.ActivityIcon,
                  separatorBefore: false,
                  label: t('rail.server.module.services.title', 'Services'),
                  onSelect: () => openServerModule('services'),
                },
              ]
            : [],
        )
        .concat([
          {
            id: 'rail-customize',
            icon: icons.SlidersHorizontalIcon,
            separatorBefore: true,
            label: t('rail.customize', 'Customize rail…'),
            onSelect: () => {
              setRailDialogOpen(true)
            },
          },
        ])
    },
    unread: () => feedStore.unreadCount(),
    operations: () => ({
      count: operations.activeCount(),
      progress: operations.progress()?.fraction ?? 0.24,
      title: operationsView.title(),
    }),
    onOpenCommands: () => qc.showPalette(),
    rightOpen: () => inspectorOpen(),
    onToggleRight: () => {
      sidebar?.toggleCollapsed()
    },
    onOpenSettings: () => {
      openSettingsPane()
    },
    updateIndicator: {
      available: () => updateController.state().kind !== 'hidden',
      title: () => t('app.update.available', 'Update available'),
      onActivate: () => updateController.showOffer(),
    },
  })

  // The snippet palette chord (⌥⌘P, snippets/chord.ts) — ONE opener, wired
  // here, reached from terminal input and the editor's arbiter chain; both
  // delegate through the pane's TerminalContent (AD-8). The chord is
  // consumed before it becomes a session intent (design §10.1, bead nocx-jj77).
  tm.onSnippetChord = () => qc.showSnippets()

  // ⌥⌘N: one keystroke from the impulse to the first character (design
  // §6.3). Document-level, like the palette's chord: a note is not the
  // pane's business, and the pane's own boundaries have nothing to add to
  // this one.
  document.addEventListener('keydown', (e) => {
    if (isNoteChord(e)) {
      e.preventDefault()
      void createAndOpenNote()
    }
  })

  // Cmd/Ctrl+Shift+P opens the PALETTE (nocx-4t37): commands and hosts
  // mixed, each row typed on the right; target-needing commands drill in.
  // Chosen to match the command-palette convention. The tab-strip caret
  // (wireQuickConnect above) stays the plain server list. Does not collide
  // with PaneManager (Ctrl+T/W/1-9), the terminal (single keystrokes), or
  // CodeMirror (which does not register this binding in its keymap).
  document.addEventListener('keydown', (e) => {
    if (
      (e.ctrlKey || e.metaKey) &&
      !e.altKey &&
      ((e.shiftKey && e.key === 'P') || (!e.shiftKey && e.key.toLowerCase() === 'k'))
    ) {
      e.preventDefault()
      qc.showPalette()
    }
  })

  // Ctrl/Cmd+Shift+O — reveal-or-focus the Ports sidebar view (nocx-wzc4.7).
  // Ports is no longer a tab or a palette item — it is a surface you keep
  // open beside the terminal — so the chord brings the view to the front
  // (or focuses it when it is already there) instead of opening another
  // anything.
  document.addEventListener('keydown', (e) => {
    if ((e.ctrlKey || e.metaKey) && e.shiftKey && !e.altKey && e.key.toLowerCase() === 'o') {
      e.preventDefault()
      sidebar?.revealView('ports')
    }
  })

  // One controller owns the outcome of every check (nocx-1ebrs.36): an
  // available update reaches the notice, a failure is kept with its cause —
  // logged at warn and shown in Settings > About — instead of vanishing in a
  // silent catch the way 0.6.0's did. When the checks happen is
  // update-schedule.ts.
  // The channel bridge (nocx-1ebrs.35.1): the setting is stored by the
  // backend's settings store, the check runs in the window — the renderer
  // hands the stored value across on every check, so no window-side copy of
  // update.channel can drift from the one the person set. Resolved per run,
  // never cached: the 24-hour interval and a switch in Settings both read
  // the store's current truth through this one path. A read that FAILS is a
  // failed check, not a choice of stable (nocx-vh2hr.1.35) — that decision is
  // update-channel.ts's, and this line only says where the value comes from.
  const updateChannelBridge = createUpdateChannelBridge({
    stored: async () => (await profileClient.getSnapshot()).values[UPDATE_CHANNEL_KEY],
    apply: (channel: string) => SetUpdateChannel(channel),
  })
  // One finding enters the window-owned offer, never separate presenters
  // (nocx-1ebrs.66.1.5): the controller owns the state, the activity-bar
  // indicator is its persistent place and the kit toast its announcement.
  const updateCheck = createUpdateCheck(updateController, updateChannelBridge)
  // WHEN the check runs (nocx-1ebrs.66.1.1): startup, on wake from sleep and on
  // window focus — at most once an hour — plus every four hours. It used to be
  // startup and every 24 hours, so a window kept open for days could sit
  // through a whole release; the schedule module owns the rule and the wake
  // signal it listens to (the pane wake reporter reads the same owner).
  //
  // THE FIRST CHECK WAITS FOR THE CONNECTION (review of nocx-vh2hr.1.35, major
  // 1): it used to run here, ~250 lines before `dispatcher.start()`, so the
  // settings read it needs could not succeed and the check only recorded a
  // failure. On the connection that followed, a saved `stable` matched the
  // channel already known and nothing re-checked — a quiet window missed the
  // release until the four-hour tick. `connectedOnce` is the dispatcher's own
  // first `online` state, which is the moment `update.channel` can be read.
  void startUpdateSchedule({ check: () => updateCheck.run(), ready: connectedOnce(dispatcher) })

  // ── Vault dialogs ────────────────────────────────────────────────────
  // Mounted at the app level so they float over every page, not just Settings.
  const vaultRoot = document.createElement('div')
  document.body.append(vaultRoot)
  render(
    () => (
      <>
        <Show when={vaultController.showSetup()}>
          <SetupDialog
            open={vaultController.showSetup()}
            onClose={() => vaultController.closeSetup()}
            onSetupComplete={() => vaultController.onSetupDone()}
            vaultClient={vaultClient}
          />
        </Show>
        <Show when={vaultController.showUnlock()}>
          <UnlockDialog
            open={vaultController.showUnlock()}
            onClose={() => {
              // Report cancellation for backend-initiated requests.
              if (pendingBackendUnlock) {
                vaultClient
                  .unlockResolved({ requestId: pendingBackendUnlock, outcome: 'cancelled' })
                  .catch(() => {})
                pendingBackendUnlock = null
              }
              vaultController.closeUnlock()
            }}
            onUnsealed={() => {
              // Report success for backend-initiated requests.
              if (pendingBackendUnlock) {
                vaultClient
                  .unlockResolved({ requestId: pendingBackendUnlock, outcome: 'unsealed' })
                  .catch(() => {})
                pendingBackendUnlock = null
              }
              vaultController.onUnsealDone()
            }}
            vaultClient={vaultClient}
            vaultStatus={vaultController.status()}
            reason={vaultController.unlockReason()}
          />
        </Show>
        {/* ONE surface, two kinds (ADR-zb1e12cx): a connection password is
            the ordinary ask, and the passphrase of a config-named encrypted
            key is the same ask answered through the SAME key-passphrase
            component the vault path uses — never a second dialog. */}
        <Show when={pendingConnectionPassword()} keyed>
          {(ask) => (
            <Show
              when={ask.kind === 'passphrase'}
              fallback={
                <ConnectionPasswordPrompt
                  open
                  ask={ask}
                  client={profileClient}
                  onDone={() => dismissConnectionPassword(ask.requestId)}
                />
              }
            >
              <KeyPassphrasePrompt
                open
                keyName={ask.key || `${ask.user}@${ask.host}`}
                client={profileClient}
                ephemeral={ask}
                onDone={() => dismissConnectionPassword(ask.requestId)}
              />
            </Show>
          )}
        </Show>
        <Show when={activeAgentHostApproval()} keyed>
          {(ask) => (
            <AgentApprovalDialog
              executable={ask.executable}
              digest={ask.digest}
              workspace={ask.workspace}
              machine={ask.machine}
              busy={agentHostApprovalBusy()}
              onDecide={decideAgentHostApproval}
            />
          )}
        </Show>
        <Show when={activeApproval()} keyed>
          {(ask) => (
            <AgentApprovalPrompt
              open
              ask={ask}
              busy={approvalBusy()}
              copy={(text) => clipboard.writeText(text)}
              onDecide={(approved, scope) => void decideApproval(approved, scope)}
              // A session in the question is named by the pane that holds
              // it, through the tab strip's own derivation (nocx-vnzek) —
              // the same one the answer's tool-call lines read — together
              // with the machine that pane is talking to (nocx-njn8s), so
              // the question says where a command would actually land.
              sessionWhere={(id) => tm.sessionWhere(id)}
            />
          )}
        </Show>
        <Show when={pendingOpenHostKey()} keyed>
          {(request) => (
            <HostKeyDialog
              evidence={request.evidence}
              helperAsk={null}
              busy={openHostKeyBusy()}
              onAcceptHostKey={() => void acceptOpenHostKey(request)}
              onChooseMethod={() => {}}
              onTrustAndConnect={() => {}}
              onClose={() => openHostKeys.settle(request, false)}
            />
          )}
        </Show>
        <Show when={pendingHelperConsentAsk()} keyed>
          {(request) => (
            <HostKeyDialog
              evidence={request.evidence.hostKey}
              helperAsk={{
                fingerprint: request.evidence.fingerprint,
                profileId: request.evidence.profileId,
              }}
              busy={helperConsentAskBusy()}
              onAcceptHostKey={() => void acceptHelperAskHostKey(request)}
              onChooseMethod={(method) =>
                void decideIntegrationMethod(request, method, {
                  profileClient,
                  helperConsentAsks,
                  setHelperConsentAskBusy,
                  showToast,
                })
              }
              // ONE GESTURE ANSWERS BOTH (ADR-bkck70qh, `nocx-oalo1.8.1`): the
              // ask arrived with an unknown key, so trusting it and recording
              // the method are one decision and settle the ask once — the open
              // that asked is retried immediately, as the single post-confirm
              // auth round.
              onTrustAndConnect={(method) =>
                void trustAndDecideIntegrationMethod(request, method, {
                  profileClient,
                  helperConsentAsks,
                  setHelperConsentAskBusy,
                  showToast,
                })
              }
              onClose={() => helperConsentAsks.settle(request, null)}
            />
          )}
        </Show>
      </>
    ),
    vaultRoot,
  )
  let connectionGeneration = 0
  let initialPaneStarted = false

  const closeBackendDialogs = (): void => {
    vaultController.closeSetup()
    vaultController.closeUnlock()
    pendingBackendUnlock = null
    setConnectionPasswordRequests([])
    approvals.clear()
    while (pendingOpenHostKey()) {
      pendingOpenHostKey()!.abort()
    }
    setPendingOpenHostKey(null)
    setOpenHostKeyBusy(false)
    while (pendingHelperConsentAsk()) {
      pendingHelperConsentAsk()!.abort()
    }
    setPendingHelperConsentAsk(null)
    setHelperConsentAskBusy(false)
  }

  dispatcher.onConnectionStateChange((state) => {
    if (state.kind === 'online') return
    if (pendingModule !== null) {
      pendingModule = null
      notifyServerModuleOffline()
    }
    connectionGeneration += 1
    sidebar?.destroy()
    sidebar = null
    disposeRailArranger?.()
    disposeRailArranger = undefined
    closeBackendDialogs()
  })

  dispatcher.onConnect(() => {
    const generation = connectionGeneration
    void (async () => {
      await uiStateClient.load()
      if (generation !== connectionGeneration || !dispatcher.connected) return
      uiState = uiStateClient.state
      sidebarWidth = clampSidebarWidth(uiState.sidebar.width)
      sidebarWidthCtrl.apply(sidebarWidth)
      setRailModules(uiState.rail?.items ?? [])

      try {
        const snap = await profileClient.getSnapshot()
        if (generation !== connectionGeneration || !dispatcher.connected) return
        initialSettingsRevision = snap.revision
        setHiddenKindIds(hiddenNotificationKinds(snap.values))
        const nextPlacement = snap.values[PLACEMENT_KEY] ?? 'horizontal'
        if (nextPlacement !== placement) {
          placement = nextPlacement
          const newStrip =
            nextPlacement === 'vertical' ? new VerticalTabStrip() : new HorizontalTabStrip()
          wireQuickConnect(newStrip)
          tm.replaceStrip(newStrip)
        }
        reconcileThemeFromGo(snap.values[THEME_KEY] as string | undefined, appliedThemeId)
        reconcileLocaleFromGo(snap.values[LANGUAGE_KEY] as string | undefined)
        applyOutputWrap(snap.values[OUTPUT_WRAP_KEY])
        await applyTerminalFont(snap.values[TERMINAL_FONT_KEY])
        if (generation !== connectionGeneration || !dispatcher.connected) return
        applyReasoningExpanded(snap.values[REASONING_EXPANDED_KEY])
        applyOutputCap(snap.values[OUTPUT_CAP_KEY])
        applyRestoreOnStartup(snap.values[RESTORE_ON_STARTUP_KEY])
        applyPetsSettings(
          snap.values[PETS_ENABLED_KEY],
          snap.values[PETS_SIZE_KEY],
          snap.values[PETS_PACK_KEY],
        )
      } catch {
        // Including the pet's: it does not exist until an answer has arrived,
        // so a failed fetch must still be an answer or the animal never
        // appears at all.
        applyPetsSettings(undefined, undefined, undefined)
        // The shell remains usable with declared defaults until the next
        // connection state transition supplies a fresh snapshot.
      }
      if (generation !== connectionGeneration || !dispatcher.connected) return
      observer.setRevision(initialSettingsRevision)
      if (!sidebar) mountConnectedSidebar()
      refreshCatalogProfiles()
      try {
        if (!initialPaneStarted) {
          initialPaneStarted = true
          void tm.openInitialPane({ view: FILES_VIEW_ID, collapsed: false })
        }
        await tm.initialPaneReady
        if (generation !== connectionGeneration || !dispatcher.connected) return
        // A reconnect can be the first time this window reaches the
        // installed server. Refresh the journal even when health reports a hold.
        await ReportHealthy().finally(async () => {
          await startupUpdateState
          if (generation === connectionGeneration && dispatcher.connected) {
            await updateController.restore()
          }
        })
      } catch (err) {
        log.warn('nocx: the window could not certify the update', {
          error: err instanceof Error ? `${err.name}: ${err.message}` : String(err),
        })
      }
    })()
  })

  // The frozen-line drift instrument (nocx-4n6sj): switched off, and the
  // console surface is how it gets switched on for a week of dogfooding.
  installCellDriftApi()

  // The dispatcher owns the first socket attempt; all stable clients, roots,
  // handlers and the connection-scoped lifecycle above are now installed.
  dispatcher.start()
}

try {
  main()
} catch (err) {
  log.error('nocx: main error', { message: (err as Error).message })
}
