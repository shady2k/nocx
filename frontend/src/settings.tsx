/**
 * SettingsComponent — Solid rewrite of the settings surface.
 *
 * Replaces the imperative SettingsViewImpl + SettingsContent rendering
 * (both deleted in this commit).  Domain logic stays in settings-domain.ts.
 * ExportSection is rendered as a child component — no mountExportSection.
 *
 * Two defects fixed (not preserved):
 *   - nocx-x6w9: exactly ONE search box and ONE modified filter (both in rail)
 *   - nocx-ucxl: clicking a rail section always changes the content pane
 *
 * Uses the Page layout primitives (nocx-imkb.1) and the UI kit (nocx-vxqj.4).
 */

import {
  For,
  Show,
  untrack,
  createSignal,
  createMemo,
  createEffect,
  onMount,
  onCleanup,
} from 'solid-js'
import { createStore } from 'solid-js/store'
import { currentPlatform } from './platform'
import { ConnectionsView } from './connections'
import { SecretsSection } from './secrets'
import { SnippetsSection } from './snippets/snippets-settings'
import { UpdatesSection } from './updates-section'
import { reconcileRailPages, type SettingsPage } from './settings-rail-pages'
import type { SnippetsStore } from './snippets/snippets-store'
import { AssistantPermissionsSection } from './assistant-permissions-section'
import { Tabs } from './ui/tabs'
import { EmptyState } from './ui/empty-state'
import type { RemoteReconnectTarget } from './settings-content'
import type { PolicyClient } from './policy-client'
import { AgentAccessSection } from './agent-access-section'
import type { AgentAccessClient } from './agent-access-client'
import { AgentRecordsSection } from './agent-records-section'
import { AgentInstalledSection } from './agent-installed-section'
import type { AgentRecordsClient } from './agent-records-client'
import { AgentEmittingSection } from './agent-emitting-section'
import { AgentCalibrationSection } from './agent-calibration-section'
import { AgentRulesSection } from './agent-rules-section'
import type { EmittingClient } from './emitting-client'
import type { AgentRulesClient } from './agent-rules-client'
import type { CalibrationClient } from './calibration-client'
import type { TypingClient } from './typing-client'
import type { FootprintClient } from './footprint-client'
import type { AgentClient } from './agent'
import type { RolesClient } from './roles-client'
import type { ProfileClient, SSHProfile } from './profiles'
import type { DialogClient } from './dialog-client'
import { SettingsObserver } from './settings-observer'
import {
  AcceptedSnapshot,
  applyAcceptedSnapshot,
  canResetSetting,
  fieldSaveError,
  isSettingModified,
  monotonicRevisionPolicy,
  numberRangeCaption,
  numberRangeError,
  textLengthCaption,
  textLengthError,
  reconnectRevisionPolicy,
  recordSaveOutcome,
  sectionBlocks,
  unitLabel,
  type Copy,
  type Declaration,
  type RevisionPolicy,
  type SettingsMatrix,
  type SaveOutcome,
  type SettingsMirror,
  type SettingsGroup,
  type SettingsSnapshot,
} from './settings-domain'
import { BackupRestoreSection } from './backup-restore-section'
import { AboutSection } from './about-section'
import type { AboutClient } from './about-client'
import type { UpdateCheckController, UpdateCheckOutcome } from './update-check'
import type { ClipboardAccess } from './clipboard'
import { VaultSection } from './vault'
import { log } from './log'
import {
  Page,
  PageSection,
  RecordRow,
  type PageScrollerHandle,
  SearchField,
  Checkbox,
  Select,
  TextField,
  Button,
  Badge,
  Field,
  GroupedRail,
  type GroupedRailItem,
  IconButton,
  StatusCard,
  ToggleMatrix,
  CodeBlock,
  Section,
} from './ui'
import type { ConnectionRestartAction } from './ui/connection-overlay'
import { showToast } from './ui/toast'
import { ResetIcon } from './ui/icons'
import { Slider } from './ui/slider'
import { PetPreview } from './pets/preview'
import { systemPromptText } from './systemprompt'
import { t, tPlural } from './i18n/locale-model'
import {
  detachedOutputSentence,
  historyUnavailableSentence,
  type HistoryStatus,
  type HistoryStatusStore,
} from './history-status'
import { checkoutsUnavailableSentence } from './checkouts-status'
import type { CheckoutsStatusStore } from './checkouts-status'
import type { CheckoutsStatus } from './generated/checkouts.status'

/** The generated settings page that explains the standing prompt. */
const INSTRUCTIONS_SECTION = 'Instructions'

/** The section whose controls the history degrade contradicts. It is the
 *  Go-declared section string (internal/settings/settings.go), matched here
 *  rather than carried on settings.describe: the wire has no section object
 *  at all, and inventing one so that one section can carry one notice would
 *  make every future section-level fact a schema change. */
const HISTORY_SECTION = 'History'
const PETS_SECTION = 'Pets'
/** The section `worktrees.idleDays` is declared in (internal/settings),
 *  whose control the sweep's degrade contradicts. */
const WORKTREES_SECTION = 'Worktrees'
const UPDATES_SECTION = 'Updates'
/** The section the Answers & Models page owns: the assistant's answer
 *  behaviour, above the agent rows that say which model may answer. */
const ANSWERS_SECTION = 'Answers'

/** The clipboard an embedding without one hands the About page. It refuses
 *  rather than resolving: a Copy button that reports success while nothing was
 *  written is the silent degrade AGENTS.md forbids, and the page already
 *  surfaces a refusal. */
const unavailableClipboard: ClipboardAccess = {
  readText: () => Promise.reject(new Error('no clipboard in this window')),
  writeText: () => Promise.reject(new Error('no clipboard in this window')),
}

/**
 * SCREEN DETECTION — the one page that holds the three views of how nocx reads
 * an agent's screen (v0.9.1 regrouping).
 *
 * The rule that reads a pane, the live screen the rule is reading, and the
 * calibration that checks whether it read correctly are one job seen from
 * three ends: a rule written blind is a dead rule, and a calibration with no
 * place to read its evidence is a quiz. They were three rail rows, which made
 * a person leave the rule to go and look at its effect. They are three tabs of
 * one page now.
 *
 * ONLY THE OPEN TAB IS MOUNTED. `Tabs` renders every panel and hides the ones
 * that are not current, which is right for a form whose fields keep their
 * state — and wrong here: the live screen POLLS a pane on a timer that lives
 * with the component, so a hidden panel would go on reading a screen nobody
 * is looking at. That is the interval `AgentEmittingSection` documents as its
 * whole contract ("a surface that has gone away asks nothing"). The panel
 * therefore mounts its section only while it is the active tab; each view
 * loads when it is opened, exactly as its own page did.
 *
 * THE TAB, NOT THE PAGE, CARRIES THE HEADING. Each of the three sections
 * renders its own `PageSection` — a title and the one explanation of what that
 * view is for — so wrapping them in a fourth one drew two headings a few
 * pixels apart, the page's own and the view's, saying nearly the same thing.
 * The tab labels are the page's navigation, the open view's `PageSection` is
 * its heading, and there is exactly one of each on screen.
 */
function ScreenDetectionPage(props: {
  rulesClient?: AgentRulesClient
  emittingClient?: EmittingClient
  calibrationClient?: CalibrationClient
  typingClient?: TypingClient
  paneName?: (sessionId: string) => string | null
}) {
  const [tab, setTab] = createSignal<'rules' | 'live' | 'calibrate'>('rules')
  return (
    <Tabs
      orientation="horizontal"
      ariaLabel={t('settings.fallback.detection.tabs', 'Screen detection views')}
      active={tab()}
      onChange={(id) => setTab(id as 'rules' | 'live' | 'calibrate')}
      items={[
        {
          id: 'rules',
          label: t('settings.fallback.rules.title', 'Agent rules'),
          content: () => (
            <Show when={tab() === 'rules'}>
              <AgentRulesSectionSlot client={props.rulesClient} />
            </Show>
          ),
        },
        {
          id: 'live',
          label: t('settings.fallback.screens.title', 'Live screen'),
          content: () => (
            <Show when={tab() === 'live'}>
              <AgentEmittingSectionSlot client={props.emittingClient} nameOf={props.paneName} />
            </Show>
          ),
        },
        {
          id: 'calibrate',
          label: t('settings.fallback.calibrate.title', 'Calibrate'),
          content: () => (
            <Show when={tab() === 'calibrate'}>
              <AgentCalibrationSectionSlot
                client={props.calibrationClient}
                typing={props.typingClient}
                nameOf={props.paneName}
              />
            </Show>
          ),
        },
      ]}
    />
  )
}

/** One tab's body: the section when its client exists, the sentence saying
 *  which half is missing when it does not. A component page is registered
 *  unconditionally — a surface that appears only once some other state exists
 *  is how a feature ships unreachable. */
function AgentRulesSectionSlot(props: { client?: AgentRulesClient }) {
  return (
    <Show
      when={props.client}
      fallback={
        <PageSection title={t('settings.fallback.rules.title', 'Agent rules')}>
          {t(
            'settings.fallback.rules.body',
            'Editing the rules nocx reads your agents with is not available in this window.',
          )}
        </PageSection>
      }
    >
      <AgentRulesSection client={props.client!} />
    </Show>
  )
}

function AgentEmittingSectionSlot(props: {
  client?: EmittingClient
  nameOf?: (sessionId: string) => string | null
}) {
  return (
    <Show
      when={props.client}
      fallback={
        <PageSection title={t('settings.fallback.screens.title', 'Live screen')}>
          {t(
            'settings.fallback.screens.body',
            'What an agent is emitting is not available in this window.',
          )}
        </PageSection>
      }
    >
      <AgentEmittingSection client={props.client!} nameOf={props.nameOf} />
    </Show>
  )
}

function AgentCalibrationSectionSlot(props: {
  client?: CalibrationClient
  typing?: TypingClient
  nameOf?: (sessionId: string) => string | null
}) {
  // BOTH OR NEITHER, the same rule the backend gates the calibration's two
  // methods with: this view's headline claim is that nocx may type into a pane
  // running this agent, and the control that checks it is the typing client.
  return (
    <Show
      when={props.client && props.typing}
      fallback={
        <PageSection title={t('settings.fallback.calibrate.title', 'Calibrate')}>
          {t(
            'settings.fallback.calibrate.body',
            'Calibrating an agent is not available in this window.',
          )}
        </PageSection>
      }
    >
      <AgentCalibrationSection
        client={props.client!}
        typing={props.typing!}
        nameOf={props.nameOf}
      />
    </Show>
  )
}

/** Stable DOM id for a setting row, derived from the declaration key. */
export function keyToDomId(key: string): string {
  return 'st-setting-' + encodeURIComponent(key)
}

/**
 * The backend's exact save refusal, in a person's words.
 *
 * The wire carries the registry's error verbatim — `settings: "key"
 * validation failed: …` and the Go sentinels beneath it — because a
 * developer wants that text in a log. A person watching a save fail does
 * not: the prefix names a package, and the sentinel answers a question they
 * never asked. The same rule as malformed-reason.ts: the wire keeps the
 * precise reason and the renderer says what it means.
 *
 * The validation shape carries its own message after the prefix
 * (`value must not be empty`, `"x" is not a valid option`) — stripping the
 * machine prefix IS the mapping. Everything else collapses to one honest
 * sentence rather than surfacing a transport string.
 */
function settingSaveErrorSentence(raw: string): string {
  const validation = /^settings: "[^"]*" validation failed: (.+)$/.exec(raw)
  if (validation) return validation[1]
  if (raw === 'settings: store is read-only') {
    return 'This setting could not be saved — the store is read-only'
  }
  return 'This setting could not be saved'
}
// ── Types ──────────────────────────────────────────────────────────────

/**
 * The catalogue, as the settings domain consumes it: one lookup for a finished
 * string and one for a word that depends on the number beside it. Built once,
 * here, because the domain stays framework-neutral and cannot read the locale
 * signal itself (settings-domain.ts's `Copy`).
 */
const COPY: Copy = { text: t, count: tPlural }

// The wire declaration (with its Min/Max/unit validation) lives in the
// settings domain; the screen renders from it and never validates itself.

type LoadState = 'loading' | 'ready' | 'failed' | 'empty'

export interface SettingsComponentHandle {
  focus(): void
  scrollToKey(key: string): void
  /**
   * Show the Connections page with a blank profile open for editing — the
   * quick-connect palette's "New connection" entry point.
   */
  newConnection(): void
  /**
   * Show the Connections page with a SAVED connection's editor open on the
   * host-integration field — the far helper axis's `host-settings` action
   * (ADR-727g63tr decision 2, nocx-oalo1.6.3).
   */
  editConnection(profileId: string): void
  /**
   * Show the Secrets page with the add dialog open — the prompt's '@'
   * picker offering to create a secret when the one you want is not there,
   * or a value field whose lock offers to store what it is holding.
   *
   * `value` is that held value (nocx-3o0ed.6). A caller with none omits it
   * and the form opens on an empty value field exactly as before.
   */
  newSecret(name?: string, value?: string): void
  /**
   * Show a component page by its registry id, with nothing else asked for —
   * the general form of the three above, for a surface that only wants the
   * page ("Manage snippets…", nocx-d346). An id no page carries shows the
   * generated sections, which is where an unrouted Settings tab already
   * lands.
   */
  openPage(id: string): void
  /** Resolves when the initial data load completes. */
  ready(): Promise<void>
}

export interface SettingsComponentProps {
  profileClient: ProfileClient
  observer?: SettingsObserver
  onConnect?: (profile: SSHProfile) => void
  vaultController?: import('./vault').VaultController
  vaultClient?: import('./vault-client').VaultClient
  /** The one secret picker source (nocx-3o0ed.4) — the panel behind every
   *  value field's lock, on this pane's Connections page as
   *  much as in the API workbench. */
  secretSource?: import('./ui/secret-picker').SecretPickerSource
  dialogClient?: DialogClient
  /** Remote footprint (nocx-mlm7 P10) for the Connections page. Absent in
   *  the dev-web harness; the section then renders nothing. */
  footprintClient?: FootprintClient
  rolesClient?: RolesClient
  /** The assistant's control-plane client (nocx-edio). Absent in the
   *  dev-web harness; agent status is then unavailable. */
  agentClient?: AgentClient
  /** The snippet library (nocx-gjnr) — the SAME store the palette reads, so
   *  a snippet saved here is in the next fire without a notification on the
   *  wire (design §6). Absent in an embedding with no snippets service. */
  snippetsStore?: SnippetsStore
  /** Whether durable command history is actually running (nocx-rtg0.15).
   *  The History section's five controls all describe a store, so when
   *  there is no store the section has to say so where the user is looking
   *  — a soft degrade visible only in a log is how a feature that does not
   *  exist survives a release. Absent in an embedding with no backend; the
   *  section then makes no claim either way. */
  historyStatus?: HistoryStatusStore
  /** Whether the checkout sweep can run (nocx-xn63t.1.6). Absent in an
   *  embedding with no backend; the section then makes no claim either
   *  way. */
  checkoutsStatus?: CheckoutsStatusStore
  /** Reads what build this is, for the About page (nocx-8bbp). Absent in an
   *  embedding with no backend; the page then says it could not read the
   *  build rather than drawing rows of nothing. */
  aboutClient?: AboutClient
  restartServer?: ConnectionRestartAction
  remoteReconnectTargets?: () => readonly RemoteReconnectTarget[]
  /** The clipboard the About page's Copy diagnostics writes through. Injected
   *  rather than reached for, because the platform seam is what a test
   *  substitutes and what refuses in a non-secure context. */
  clipboard?: ClipboardAccess
  /** Why the last automatic update check failed, or null when it succeeded
   *  (nocx-1ebrs.36). Passed through to the About page, whose card is the
   *  product-visible half of a check that can fail. */
  updateCheckError?: UpdateCheckController['error']
  /** Runs one update check through the shared controller, for the About
   *  page's Check for updates action (nocx-1ebrs.55). Absent in an
   *  embedding with no updater, which then offers no dead button. */
  checkForUpdates?: () => Promise<UpdateCheckOutcome | null>
  /** The agent policy client (ADR-0020 §7 as amended). Absent in
   *  embeddings that never configure the agent; the page then says so. */
  policyClient?: PolicyClient
  /** What an enrolled pane is emitting, and what its rule reads on it
   *  (nocx-02uci). Optional like every other client here: without it the page
   *  is still registered and says so, because a surface that appears only once
   *  some other state exists is how a feature ships unreachable. */
  emittingClient?: EmittingClient
  agentAccessClient?: AgentAccessClient
  /** The live launch records shared with the wrappers and coordinator. */
  agentRecordsClient?: AgentRecordsClient
  /** The guided calibration (nocx-etejh). Optional like every other client
   *  here: without it the page is still registered and says so. */
  calibrationClient?: CalibrationClient
  /** A person's own rule for an agent (nocx-y6w66). Optional like every other
   *  client here: without it the page is still registered and says so. */
  rulesClient?: AgentRulesClient
  typingClient?: TypingClient
  /** What the window calls a pane. The emitting view's picker lists panes the
   *  backend named by session id and agent; this is what turns one into the
   *  name on the tab. Optional — without it the picker says what the wire
   *  said, which is honest and unmemorable. */
  paneName?: (sessionId: string) => string | null
  ref?: { current: SettingsComponentHandle | null }
}

// ── Root component ─────────────────────────────────────────────────────

export function SettingsComponent(props: SettingsComponentProps) {
  // ── State ──────────────────────────────────────────────────────────
  const [declarations, setDeclarations] = createSignal<Declaration[]>([])
  const [values, setValues] = createStore<Record<string, unknown>>({})
  const [draftValues, setDraftValues] = createStore<Record<string, unknown>>({})
  const [overridden, setOverridden] = createSignal<Set<string>>(new Set())
  const [errors, setErrors] = createStore<Record<string, string>>({})
  const [revision, setRevision] = createSignal(0)
  const [loadState, setLoadState] = createSignal<LoadState>('loading')
  const [searchQuery, setSearchQuery] = createSignal('')
  const [modifiedOnly, setModifiedOnly] = createSignal(false)
  /** The built-in system prompt is reference material, not a setting: it sits
   *  below the person's own instructions, closed, so it cannot push their
   *  field off the first screen (ALX-3571). */
  const [promptOpen, setPromptOpen] = createSignal(false)
  const [activeComponentPage, setActiveComponentPage] = createSignal<string | null>(null)
  // A counter rather than a flag: the Connections page has to start a blank
  // profile every time the palette asks, including the second time, and a
  // boolean would need a reset that both sides have to remember to do. Zero
  // means "nobody asked", which is what a normally-opened Settings tab reads.
  const [newConnectionRequest, setNewConnectionRequest] = createSignal(0)
  // The same counter shape, carrying the profile the axis named: a request
  // made before the Settings tab mounted must survive until it does.
  const [editConnectionRequest, setEditConnectionRequest] = createSignal<{
    id: string
    seq: number
  } | null>(null)
  const [newSecretRequest, setNewSecretRequest] = createSignal(0)
  const [newSecretName, setNewSecretName] = createSignal('')
  const [newSecretValue, setNewSecretValue] = createSignal('')
  const [sectionFilter, setSectionFilter] = createSignal<string | null>(null)
  // The rail's group catalogue and the section→group mapping, straight from
  // the settings.describe snapshot. The rail renders from these; there is no
  // lookup table in the frontend (nocx-dgsp).
  const [groups, setGroups] = createSignal<SettingsGroup[]>([])
  const [sectionGroups, setSectionGroups] = createSignal<Record<string, string>>({})
  // Durable-history availability, mirrored from the store so the section can
  // render it. null is "not read yet" and renders nothing — a surface shows
  // its placeholder rather than a lie in either direction.
  const [historyStatus, setHistoryStatus] = createSignal<HistoryStatus | null>(null)
  onMount(() => {
    const store = props.historyStatus
    if (store === undefined) return
    setHistoryStatus(store.status())
    onCleanup(store.subscribe((s) => setHistoryStatus(s)))
  })
  /** The two lines of the History notice, or null when there is nothing to
   *  say. One owner for the words (history-status.ts) — the recall panel
   *  tells the same person the same thing a moment later. */
  const historyNotice = createMemo(() => historyUnavailableSentence(historyStatus()))
  // The checkout sweep's degrade (nocx-xn63t.1.6), mirrored the same way
  // the history one above is: the store is the mirror, the signal re-renders.
  const [checkoutsStatus, setCheckoutsStatus] = createSignal<CheckoutsStatus | null>(null)
  createEffect(() => {
    const store = props.checkoutsStatus
    if (store === undefined) {
      setCheckoutsStatus(null)
      return
    }
    setCheckoutsStatus(store.status())
    // onCleanup, exactly as the history subscription above: an unsubscribe
    // RETURNED from a createEffect is not cleanup — Solid ignores the
    // return value, so the store kept every listener the component ever
    // registered and the mirror kept writing into a disposed scope.
    onCleanup(store.subscribe(setCheckoutsStatus))
  })
  const checkoutsNotice = createMemo(() => checkoutsUnavailableSentence(checkoutsStatus()))
  /** And the other thing the History section may have to say: what these
   *  switches do to a session whose window is closed. A separate memo because
   *  it is a separate fact, and for the sharper reason of the two — it is not
   *  about the history panel at all, it is about the terminal stopping, and
   *  this is the only screen where the cause is visible. */
  const detachedNotice = createMemo(() => detachedOutputSentence(historyStatus()))

  // Promise that resolves when the initial data load finishes.
  let resolveReady: () => void
  const readyPromise = new Promise<void>((resolve) => {
    resolveReady = resolve
  })

  // PageScroller handle (received via Page's scrollerRef).
  let scrollerHandle: PageScrollerHandle = { scrollToElement: () => {} }

  // ── Observer ───────────────────────────────────────────────────────
  let cleanupObserver: (() => void) | null = null

  onCleanup(() => {
    cleanupObserver?.()
  })

  function startObserver(): void {
    if (!props.observer) return
    cleanupObserver = props.observer.start(() => {
      void refresh(reconnectRevisionPolicy)
    })
    props.observer.setRevision(revision())
  }

  // ── Data loading ───────────────────────────────────────────────────

  async function refresh(accept: RevisionPolicy = monotonicRevisionPolicy): Promise<void> {
    // A PAGE THAT HAS ALREADY LOADED KEEPS WHAT IT HAS while a refresh is in
    // flight. `loading` is page-wide: the rail and every generated section are
    // rendered only while it says ready, so a refresh that started after the
    // page had loaded took the whole body off screen until its answer came
    // back. A settings.changed from another window or a reconnect does exactly
    // that, and on a slow wire the settings a person was using vanished and
    // came back — the tab-placement select a spec had just navigated to was
    // simply not there for the length of the refresh (nocx-atpw5.1.7). Only a
    // page that has nothing yet, or a retry after a failure, shows the status.
    const settled = loadState() === 'ready' || loadState() === 'empty'
    if (!settled) setLoadState('loading')
    try {
      const [desc, snap] = await Promise.all([
        props.profileClient.describeSettings(),
        props.profileClient.getSnapshot(),
      ])
      const decls = (desc.declarations ?? []).filter(
        (d) => d.key !== 'experimental.linuxGPU' || currentPlatform() === 'linux',
      )
      setDeclarations(decls)
      setGroups(desc.groups ?? [])
      setSectionGroups(desc.sectionGroups ?? {})

      const rawSnap: SettingsSnapshot = {
        values: snap.values ?? {},
        overridden: snap.overridden ?? [],
        revision: snap.revision ?? 0,
      }
      const accepted = accept(revision(), rawSnap)
      if (accepted) {
        const nextState = applyAcceptedSnapshot(accepted)
        applyMirror(nextState)
        props.observer?.setRevision(nextState.revision)
      }

      setLoadState(decls.length === 0 ? 'empty' : 'ready')
    } catch {
      // A refresh that fails keeps the page it already had: the failure is of
      // the update, and blanking loaded settings for a transient wire error is
      // the same defect from the other side. The next change or reconnect asks
      // again; a page with nothing yet still says so and offers Retry.
      if (!settled) setLoadState('failed')
    }
  }

  function applyMirror(m: SettingsMirror): void {
    for (const [k, v] of Object.entries(m.values)) setValues(k, v as never)
    for (const k of Object.keys(values)) {
      if (!(k in m.values)) setValues(k, undefined as never)
    }
    for (const [k, v] of Object.entries(m.draftValues)) setDraftValues(k, v as never)
    for (const k of Object.keys(draftValues)) {
      if (!(k in m.draftValues)) setDraftValues(k, undefined as never)
    }
    setOverridden(new Set(m.overridden))
    for (const [k, v] of Object.entries(m.errors)) setErrors(k, v)
    for (const k of Object.keys(errors)) {
      if (!(k in m.errors)) setErrors(k, undefined as never)
    }
    setRevision(m.revision)
  }

  function toMirror(): SettingsMirror {
    const v: Record<string, unknown> = {}
    for (const k of Object.keys(values)) v[k] = values[k]
    const dv: Record<string, unknown> = {}
    for (const k of Object.keys(draftValues)) dv[k] = draftValues[k]
    const e: Record<string, string> = {}
    for (const k of Object.keys(errors)) e[k] = errors[k]
    return {
      values: v,
      draftValues: dv,
      overridden: overridden(),
      errors: e,
      revision: revision(),
    }
  }

  onMount(() => {
    startObserver()
    void refresh().then(() => resolveReady())
  })

  // ── Derived: filtered declarations ─────────────────────────────────

  const filteredDeclarations = createMemo(() => {
    let filtered = declarations()
    const q = searchQuery().toLowerCase()
    const sf = sectionFilter()

    // Section filter (nocx-ucxl): clicking a nav item always changes content.
    // A search overrides it — searching within one section would silently hide
    // the setting the user is looking for and give no hint that it did.
    if (sf !== null && q === '') {
      filtered = filtered.filter((d) => d.section === sf)
    }

    // Modified-only filter.
    if (modifiedOnly()) {
      filtered = filtered.filter((d) => d.control !== 'secret' && isModified(d))
    }

    // Search filter.
    if (q) {
      type Scored = { decl: Declaration; score: number }
      const scored: Scored[] = []
      for (const d of filtered) {
        const score = searchScore(d, q)
        if (score > 0) scored.push({ decl: d, score })
      }
      scored.sort((a, b) => b.score - a.score)
      filtered = scored.map((s) => s.decl)
    }

    return filtered
  })

  const isSearching = createMemo(() => searchQuery().length > 0)

  // ── Derived: sections (registry pages) ─────────────────────────────

  const sections: () => string[] = createMemo(() => {
    const seen = new Set<string>()
    const result: string[] = []
    for (const d of declarations()) {
      if (!seen.has(d.section)) {
        seen.add(d.section)
        result.push(d.section)
      }
    }
    return result
  })

  /** Section title → its minted translation key (settings.describe ships it
   * on every declaration of the section; the first declaration wins — the
   * registry guarantees they agree, the key is a pure function of the
   * title). */
  const sectionKeys = createMemo(() => {
    const m = new Map<string, string>()
    for (const d of declarations()) {
      if (d.sectionKey !== undefined && !m.has(d.section)) m.set(d.section, d.sectionKey)
    }
    return m
  })

  /** The section's display title: its Russian entry under ru, the English
   * section name otherwise. */
  const sectionTitle = (s: string): string => {
    const key = sectionKeys().get(s)
    return key !== undefined ? t(key, s) : s
  }

  /** The typed page registry — generated sections + component pages. */
  const settingsPages = createMemo<SettingsPage[]>(() => {
    const generated: SettingsPage[] = sections().map((s) => ({
      kind: 'generated' as const,
      id: s,
      title: s,
      titleKey: sectionKeys().get(s),
      groupId: sectionGroups()[s],
    }))
    const backupPage: SettingsPage = {
      kind: 'component',
      id: 'backup',
      title: t('settings.page.backup.title', 'Backup & Restore'),
      groupId: 'application',
      scrollMode: 'page',
      renderContent: () => <BackupRestoreSection profileClient={props.profileClient} />,
    }
    const connectionPage: SettingsPage = {
      kind: 'component',
      id: 'connections',
      scrollMode: 'contained',
      title: t('settings.page.connections.title', 'Connections'),
      renderContent: () => (
        <ConnectionsView
          client={props.profileClient}
          vaultController={props.vaultController}
          vaultClient={props.vaultClient}
          secretSource={props.secretSource}
          dialogClient={props.dialogClient}
          footprintClient={props.footprintClient}
          onConnect={props.onConnect}
          newProfileRequest={newConnectionRequest()}
          editProfileRequest={editConnectionRequest()}
          onNavigateToSecrets={() => setActiveComponentPage('secrets')}
        />
      ),
    }
    const secretsPage: SettingsPage = {
      kind: 'component',
      id: 'secrets',
      title: t('settings.fallback.secrets.title', 'Secrets'),
      groupId: 'vault',
      scrollMode: 'contained',
      renderContent: () => (
        <Show
          when={props.vaultClient && props.vaultController}
          fallback={
            <PageSection title={t('settings.fallback.secrets.title', 'Secrets')}>
              {t(
                'settings.fallback.secrets.body',
                'Vault secrets are not available in this window.',
              )}
            </PageSection>
          }
        >
          <SecretsSection
            vaultClient={props.vaultClient!}
            vaultController={props.vaultController!}
            dialogClient={props.dialogClient}
            profileClient={props.profileClient}
            addSecretRequest={newSecretRequest()}
            addSecretName={newSecretName()}
            addSecretValue={newSecretValue()}
          />
        </Show>
      ),
    }
    const vaultPage: SettingsPage = {
      kind: 'component',
      id: 'vault',
      title: t('settings.fallback.protection.title', 'Protection'),
      groupId: 'vault',
      scrollMode: 'page',
      // The section is listed unconditionally — a surface that appears only
      // once some other state exists is how a feature ships unreachable. The
      // guard is for the client being absent, which the composition root never
      // does and a bare-bones embedding might; it renders a sentence rather
      // than throwing on a non-null assertion.
      renderContent: () => (
        <Show
          when={props.vaultClient && props.vaultController}
          fallback={
            <PageSection title={t('settings.fallback.protection.title', 'Protection')}>
              {t('settings.fallback.protection.body', 'Vault is not available in this window.')}
            </PageSection>
          }
        >
          <VaultSection vaultClient={props.vaultClient!} vaultController={props.vaultController!} />
        </Show>
      ),
    }
    const snippetsPage: SettingsPage = {
      kind: 'component',
      id: 'snippets',
      title: t('settings.fallback.snippets.title', 'Snippets'),
      groupId: 'application',
      scrollMode: 'contained',
      // Registered unconditionally for the same reason vaultPage is: a
      // surface that appears only once some other state exists is how a
      // feature ships unreachable — and until this page existed, the
      // library's create/update/delete/reorder had no caller at all.
      renderContent: () => (
        <Show
          when={props.snippetsStore}
          fallback={
            <PageSection title={t('settings.fallback.snippets.title', 'Snippets')}>
              {t('settings.fallback.snippets.body', 'Snippets are not available in this window.')}
            </PageSection>
          }
        >
          <SnippetsSection store={props.snippetsStore!} />
        </Show>
      ),
    }
    // ASSISTANT — what the assistant is and what it may do. Three rows, not
    // nine: the rail used to hold nine mixed items under one "Assistant"
    // heading, four of which governed the terminal agents nocx launches
    // rather than the assistant itself.
    const policyPage: SettingsPage = {
      kind: 'component',
      id: 'policy',
      title: t('settings.fallback.perms.title', 'Permissions'),
      groupId: 'assistant',
      scrollMode: 'page',
      renderContent: () => (
        <Show
          when={props.policyClient}
          fallback={
            <PageSection title={t('settings.fallback.perms.title', 'Permissions')}>
              {t(
                'settings.fallback.perms.body',
                'Your assistant permissions are not available in this window.',
              )}
            </PageSection>
          }
        >
          <AssistantPermissionsSection client={props.policyClient!} />
        </Show>
      ),
    }

    // ANSWERS & MODELS — the assistant's answer behaviour and the model that
    // answers, on one page. It OWNS the Go-declared "Answers" section, so
    // those rows render above the agent cards instead of minting a rail row
    // of their own; the page id stays `agent-installed` because it is the
    // address deep links and the assistant's "no agent can answer" entry
    // already use (ADR-anntnxdj decision 6).
    const agentInstalledPage: SettingsPage = {
      kind: 'component',
      id: 'agent-installed',
      title: t('settings.fallback.installed.title', 'Answers & Models'),
      groupId: 'assistant',
      scrollMode: 'page',
      ownsSection: ANSWERS_SECTION,
      renderContent: () => (
        <Show
          when={props.agentRecordsClient}
          fallback={
            <PageSection title={t('settings.fallback.installed.title', 'Answers & Models')}>
              {t(
                'settings.fallback.installed.body',
                'Which agents are on this computer is not available in this window.',
              )}
            </PageSection>
          }
        >
          <AgentInstalledSection
            client={props.agentRecordsClient!}
            rolesClient={props.rolesClient}
            agentClient={props.agentClient}
          />
        </Show>
      ),
    }

    // TERMINAL AGENTS — the programs nocx launches, how it launches them, and
    // on what terms. A separate group because these pages outlive any
    // assistant: a person runs pi, claude or codex in a pane whether or not
    // the assistant is configured, and the regroupping put them where that
    // is visible (nocx-t72hg, v0.9.1).

    // INSTALLED & LAUNCH — the launch records. The installed agents' own
    // readiness and model choices live beside the answer settings; this page
    // is the command, arguments, environment and resume behaviour nocx uses
    // when it starts each one.
    const agentRecordsPage: SettingsPage = {
      kind: 'component',
      id: 'agents',
      title: t('settings.fallback.agents.title', 'Installed & Launch'),
      groupId: 'terminal-agents',
      scrollMode: 'page',
      renderContent: () => (
        <Show
          when={props.agentRecordsClient}
          fallback={
            <PageSection title={t('settings.fallback.agents.title', 'Installed & Launch')}>
              {t(
                'settings.fallback.agents.body',
                'Agent launch records are not available in this window.',
              )}
            </PageSection>
          }
        >
          <AgentRecordsSection client={props.agentRecordsClient!} />
        </Show>
      ),
    }

    // TOOL ACCESS — which foreign programs a person admitted to nocx's tools,
    // and how to take an answer back (nocx-6jbad). It is not the assistant's
    // permissions: that page governs what NOCX'S OWN assistant may do, this
    // one lists the programs the person brought.
    const agentAccessPage: SettingsPage = {
      kind: 'component',
      id: 'agent-access',
      title: t('settings.fallback.access.title', 'Tool access'),
      groupId: 'terminal-agents',
      scrollMode: 'page',
      renderContent: () => (
        <Show
          when={props.agentAccessClient}
          fallback={
            <PageSection title={t('settings.fallback.access.title', 'Tool access')}>
              {t(
                'settings.fallback.access.body',
                'Which agents are allowed is not available in this window.',
              )}
            </PageSection>
          }
        >
          <AgentAccessSection client={props.agentAccessClient!} />
        </Show>
      ),
    }

    // SCREEN DETECTION — the rule, the live screen it reads and the
    // calibration that checks the reading, as three tabs of one page. See
    // ScreenDetectionPage for why only the open tab is mounted.
    const screenDetectionPage: SettingsPage = {
      kind: 'component',
      id: 'screen-detection',
      title: t('settings.fallback.detection.title', 'Screen detection'),
      groupId: 'terminal-agents',
      scrollMode: 'page',
      renderContent: () => (
        <ScreenDetectionPage
          rulesClient={props.rulesClient}
          emittingClient={props.emittingClient}
          calibrationClient={props.calibrationClient}
          typingClient={props.typingClient}
          paneName={props.paneName}
        />
      ),
    }

    // The Updates page OWNS its section: `update.channel` is declared in Go
    // under section "Updates" (internal/settings), which would otherwise
    // mint a rail row of its own holding one select. Owning it puts the
    // channel select above what the
    // page adds on top: the Linux install-only fact the declaration cannot
    // know (nocx-1ebrs.35.1).
    const updatesPage: SettingsPage = {
      kind: 'component',
      id: 'updates',
      title: t('settings.page.updates.title', 'Updates'),
      groupId: 'application',
      scrollMode: 'page',
      ownsSection: UPDATES_SECTION,
      renderContent: () => (
        <UpdatesSection load={props.aboutClient ? () => props.aboutClient!.load() : undefined} />
      ),
    }

    const processesPage: SettingsPage = {
      kind: 'component',
      id: 'processes',
      title: t('settings.page.processes.title', 'Processes'),
      groupId: 'application',
      scrollMode: 'page',
      renderContent: () => (
        <PageSection title={t('settings.page.processes.title', 'Processes')}>
          <Show when={props.restartServer}>
            {(restart) => (
              <RecordRow
                title={t('processes.server', 'Server (nocx-server)')}
                meta={t(
                  'processes.restartDetail',
                  'The window will reconnect automatically. Live terminal and SSH sessions will continue.',
                )}
                metaLayout="wrap"
                detail={restart().feedback}
                actions={
                  <Button onClick={() => void restart().run()} disabled={restart().disabled}>
                    {restart().label}
                  </Button>
                }
              />
            )}
          </Show>
          <Show when={!props.restartServer && props.remoteReconnectTargets?.().length === 0}>
            <EmptyState
              title={t('processes.noRemoteSessions', 'No remote helper sessions to reconnect.')}
            />
          </Show>
          <For each={props.remoteReconnectTargets?.()}>
            {(target) => (
              <RecordRow
                title={target.title}
                meta={t(
                  'processes.remoteDetail',
                  'The current terminal session and command keep running.',
                )}
                metaLayout="wrap"
                actions={
                  <Button
                    onClick={target.run}
                    disabled={target.pending()}
                    data-reconnect-pane-id={target.id}
                  >
                    {t('processes.remoteReconnect', 'Reconnect remote helper')}
                  </Button>
                }
              />
            )}
          </For>
        </PageSection>
      ),
    }

    const aboutPage: SettingsPage = {
      kind: 'component',
      id: 'about',
      title: t('settings.page.about.title', 'About'),
      groupId: 'application',
      scrollMode: 'page',
      // Registered unconditionally, like the pages above it: a surface that
      // appears only once some other state exists is how a feature ships
      // unreachable. Without a client it says so, which is a state the page
      // already has for an unreachable backend.
      renderContent: () => (
        <AboutSection
          windowBuild={props.aboutClient?.windowBuild}
          load={() =>
            props.aboutClient
              ? props.aboutClient.load()
              : Promise.reject(new Error('the build description is not available in this window'))
          }
          loadDiagnostics={
            props.aboutClient ? () => props.aboutClient!.loadDiagnostics() : undefined
          }
          clipboard={props.clipboard ?? unavailableClipboard}
          updateCheckError={props.updateCheckError}
          onCheckForUpdates={props.checkForUpdates}
        />
      ),
    }
    // Reconciled, never concatenated: a component page absorbs the section
    // it declares it owns, and two pages left answering to one name are a
    // defect this refuses rather than renders (nocx-fe7fe.2).
    return reconcileRailPages([
      connectionPage,
      updatesPage,
      // BEFORE the generated pages, so the ASSISTANT group reads in the order
      // the regrouping names it: Answers & Models, Instructions, Permissions.
      agentInstalledPage,
      ...generated,
      backupPage,
      vaultPage,
      secretsPage,
      snippetsPage,
      policyPage,
      // TERMINAL AGENTS, in the order the group names them: the launch
      // records, what may use nocx's tools, and how a screen is read.
      agentRecordsPage,
      agentAccessPage,
      screenDetectionPage,
      ...(props.restartServer || props.remoteReconnectTargets ? [processesPage] : []),
      aboutPage,
    ])
  })

  /** The rail rows the grouped rail renders: every page resolved to a group
   *  (or top level), its active state and per-section modified count. */
  const railItems = createMemo<GroupedRailItem[]>(() =>
    settingsPages().map((page) => ({
      id: page.id,
      title: page.kind === 'generated' && page.titleKey ? t(page.titleKey, page.title) : page.title,
      groupId: page.groupId,
      // Accessors, not values: the row objects stay stable across navigation
      // and the rail updates them in place (Solid fine-grained updates).
      // A page's count is its section's, and an owning component page has
      // one — the dot has to follow the rows, or the rail would report a
      // change on a page that no longer exists and none on the one showing it.
      count: () =>
        modifiedBySection().get(page.kind === 'generated' ? page.id : (page.ownsSection ?? '')),
      active: () =>
        page.kind === 'component'
          ? activeComponentPage() === page.id
          : activeComponentPage() === null && sectionFilter() === page.title,
      onSelect: () => handleNavClick(page),
    })),
  )

  /**
   * The active component page, or null when a generated section is showing.
   *
   * A PAGE'S IDENTITY IS ITS ID, not the object that describes it. The body
   * renders this through a `keyed` Show, so whatever this memo hands back is
   * what decides when the subtree is destroyed and built again — and
   * `settingsPages()` mints fresh objects on every run, off `declarations()`,
   * which a refresh replaces wholesale because every answer is parsed from
   * its own JSON. Without the equality below, any settings write anywhere —
   * the person's own, a moment earlier, or another window's — rebuilt the
   * page they were working in: the chosen backup file went back to "No file
   * selected" with nothing on screen to explain it (nocx-zn386 e2e, webkit).
   */
  const activePage = createMemo<Extract<SettingsPage, { kind: 'component' }> | null>(
    () => {
      const id = activeComponentPage()
      if (id === null) return null
      const page = settingsPages().find((p) => p.id === id)
      return page !== undefined && page.kind === 'component' ? page : null
    },
    // The seed is `null`, which is also what the memo answers before anything
    // is chosen — `equals` needs a previous value to compare against on the
    // first run, and `undefined` is not one of this memo's answers.
    null,
    { equals: (prev, next) => (prev?.id ?? null) === (next?.id ?? null) },
  )

  /** The active scroll mode — derived from the active component page,
   *  falling back to 'page' for generated sections. */
  const scrollMode = createMemo(() => {
    const page = activePage()
    return page !== null && page.kind === 'component' ? page.scrollMode : 'page'
  })

  /**
   * Open on the first page rather than on everything at once.
   *
   * With no selection the body listed every section end to end and the rail
   * showed nothing as current, so the rail read as decoration. The first page
   * is the first REGISTRY page (settingsPages()[0]) — the top-level
   * Connections page — not sections()[0], which is the first generated
   * section and can sit deep inside a group (History under Application).
   * Runs once, when the sections first arrive, and only while the user has
   * not already chosen — a later re-render must not yank them back to the
   * top of the list.
   */
  createEffect(() => {
    if (sections().length === 0) return
    const first = settingsPages()[0]
    if (first === undefined) return
    // The guard reads are untracked: the effect must fire only when the data
    // arrives, never in reaction to the user's own navigation. Tracking
    // activeComponentPage here let a click's first write (acp → null) re-run
    // the effect BEFORE sectionFilter was set, re-selecting Connections and
    // yanking the click back to the top of the rail.
    if (untrack(() => sectionFilter() !== null || activeComponentPage() !== null)) return
    if (untrack(() => searchQuery() !== '')) return
    handleNavClick(first)
  })

  const modifiedCount = createMemo(() => {
    let count = 0
    for (const d of declarations()) {
      if (d.control !== 'secret' && isModified(d)) count++
    }
    return count
  })

  /**
   * Whether a refusal to save a setting should be raised as a toast.
   *
   * One refusal is NOT toasted, and the reason is not that it is routed
   * somewhere else — the element that used to render it is gone. For a
   * number whose value the declaration's range rules reject, the number
   * field's caption already states the range fact ("Must be at least 128
   * MiB" sits under the box the moment the value leaves the bounds), so the
   * person is already looking at the news. `fieldSaveError` returns
   * `undefined` for exactly that case — its comment records the defect it
   * prevents: the backend's sentence rendered directly under the caption
   * that already said the same thing, in the backend's language and wider
   * than the field's column. Toasting the same fact would be that defect
   * again. Every other refusal — an unpredicted validation, a transport
   * failure, a read-only store — is the outcome of the save call the user
   * triggered and belongs in a toast (ui/README.md "Toast"), never in the
   * document flow.
   */
  function rejectionNeedsToast(key: string, value: unknown, message: string | undefined): boolean {
    if (message === undefined) return false
    const decl = declarations().find((d) => d.key === key)
    if (decl && decl.control === 'number') {
      const numericValue = Number(value)
      if (
        !Number.isNaN(numericValue) &&
        fieldSaveError(decl, numericValue, message) === undefined
      ) {
        return false
      }
    }
    // The same reasoning one control over. A paragraph past its declared
    // length carries the bound in its own caption, permanently on screen, so
    // the backend refusing it is not news either — and `fieldSaveError` is
    // where that judgement is made for both controls rather than here for one
    // and there for the other.
    if (decl && decl.control === 'text') {
      const text = typeof value === 'string' ? value : ''
      if (fieldSaveError(decl, 0, message, text) === undefined) return false
    }
    return true
  }

  const modifiedBySection = createMemo(() => {
    const counts = new Map<string, number>()
    for (const d of declarations()) {
      if (d.control !== 'secret' && isModified(d)) {
        counts.set(d.section, (counts.get(d.section) ?? 0) + 1)
      }
    }
    return counts
  })

  // ── Visible keys set for style.display hiding ─────────────────────

  const visibleKeys: () => Set<string> = createMemo(
    () => new Set(filteredDeclarations().map((d: Declaration) => d.key)),
  )

  /**
   * The sections with something to show — the ones the body renders.
   *
   * A section with no visible row is not rendered at all rather than
   * rendered and hidden. The surface already answers "is this page
   * showing?" by unmounting: a component page's content is behind a keyed
   * `Show`, and the whole generated block is behind another. A generated
   * section is the same question, and answering it a second way left the
   * open page trailed by every other section's rows at `display: none`.
   *
   * That is not merely waste. The rows of a page nobody is on are the tail
   * of the scroller's content, so "the last setting row" — which is what
   * the browser proofs of the scroll chain measure — meant whichever row
   * happened to be declared last in the whole registry. It belonged to the
   * open section only for as long as the last-registered section happened
   * to be the one under test (nocx-avogl.4 registered one after it and the
   * proofs began measuring a row nobody can see).
   *
   * Row-level hiding stays: within a section that IS showing, search hides
   * individual rows, and Stack's `divided` variant is built for exactly
   * that (`:not(.st-vis-hidden)`).
   */
  const visibleSections: () => string[] = createMemo(() => {
    const shown = visibleKeys()
    const withRows = new Set(
      declarations()
        .filter((d) => shown.has(d.key))
        .map((d) => d.section),
    )
    return sections().filter((s) => withRows.has(s))
  })

  // ── Actions ────────────────────────────────────────────────────────

  async function saveSetting(key: string, value: unknown): Promise<void> {
    let outcome: SaveOutcome
    try {
      await props.profileClient.setSetting(key, value)
      outcome = { kind: 'accepted', value }
    } catch (err) {
      outcome = { kind: 'rejected', error: (err as Error).message, attemptedValue: value }
    }
    const nextState = recordSaveOutcome(toMirror(), key, outcome)
    applyMirror(nextState)
    if (outcome.kind === 'rejected') {
      if (rejectionNeedsToast(key, outcome.attemptedValue, outcome.error)) {
        const decl = declarations().find((d) => d.key === key)
        showToast({
          level: 'danger',
          message: t('settings.saveFailed', 'Could not save "{name}": {reason}', {
            name: decl ? declLabel(decl) : key,
            reason: settingSaveErrorSentence(outcome.error),
          }),
        })
      }
    }
  }

  async function resetSetting(key: string): Promise<void> {
    setErrors(key, undefined as never)
    try {
      await props.profileClient.resetSetting(key)
      const snap = await props.profileClient.getSnapshot()
      const rawSnap: SettingsSnapshot = {
        values: snap.values ?? {},
        overridden: snap.overridden ?? [],
        revision: snap.revision ?? 0,
      }
      const accepted = AcceptedSnapshot.accept(revision(), rawSnap)
      if (accepted) {
        const nextState = applyAcceptedSnapshot(accepted)
        applyMirror(nextState)
      }
    } catch (err) {
      const message = (err as Error).message
      setErrors(key, message)
      const decl = declarations().find((d) => d.key === key)
      showToast({
        level: 'danger',
        message: t('settings.resetFailed', 'Could not reset "{name}": {reason}', {
          name: decl ? declLabel(decl) : key,
          reason: settingSaveErrorSentence(message),
        }),
      })
    }
  }

  function handleSearchInput(value: string): void {
    setSearchQuery(value)
    // A component page owns the whole body, so typing into the search box while
    // Connections or Export was open changed the results nobody could see and
    // the box looked broken. Search is over the settings, so searching leaves
    // the page — and clearing the box returns to the section that was selected,
    // which sectionFilter has been holding all along.
    if (value !== '') setActiveComponentPage(null)
  }

  function handleNavClick(page: SettingsPage): void {
    if (page.kind === 'component') {
      setActiveComponentPage(page.id)
      setSectionFilter(null)
      setSearchQuery('')
    } else {
      setActiveComponentPage(null)
      // Selects, never toggles. Clicking the current page used to deselect it
      // and drop the user back into the everything-at-once list, which is not a
      // state the rail can show and not one anybody asked for.
      setSectionFilter(page.title)
      setSearchQuery('')
    }
  }

  // ── Keyboard handler ───────────────────────────────────────────────

  function handleKeydown(e: KeyboardEvent): void {
    if (
      e.key === '/' &&
      !(
        e.target instanceof HTMLInputElement ||
        e.target instanceof HTMLTextAreaElement ||
        e.target instanceof HTMLSelectElement
      )
    ) {
      e.preventDefault()
      document.querySelector<HTMLInputElement>('[aria-label="Search settings"]')?.focus()
    }
    if (e.key === 'Escape' && searchQuery()) {
      setSearchQuery('')
    }
  }

  // ── Expose handle ──────────────────────────────────────────────────

  const handle: SettingsComponentHandle = {
    focus(): void {
      document.querySelector<HTMLInputElement>('[aria-label="Search settings"]')?.focus()
    },
    scrollToKey(key: string): void {
      // Clear search and section filter so the target row is visible.
      setSearchQuery('')
      setSectionFilter(null)

      const row = document.getElementById(keyToDomId(key))
      if (!row) return

      scrollerHandle.scrollToElement(row)
      const control = row.querySelector<HTMLElement>('input, select, button')
      control?.focus()

      row.classList.add('ui-settings-row-highlight')
      row.addEventListener(
        'animationend',
        () => row.classList.remove('ui-settings-row-highlight'),
        { once: true },
      )
    },
    newConnection(): void {
      // Clear the filters first: with a search still active the Connections page
      // is not among the pages the rail offers, and the request would land on a
      // page nobody can see.
      setSearchQuery('')
      setSectionFilter(null)
      setActiveComponentPage('connections')
      setNewConnectionRequest((n) => n + 1)
    },
    editConnection(profileId: string): void {
      // Same filter clearing as newConnection: the page must be among the
      // ones the rail offers when the request lands.
      setSearchQuery('')
      setSectionFilter(null)
      setActiveComponentPage('connections')
      setEditConnectionRequest((prev) => ({ id: profileId, seq: (prev?.seq ?? 0) + 1 }))
    },
    newSecret(name?: string, value?: string): void {
      // Same reason as newConnection: an active search hides the page the
      // request is addressed to.
      setSearchQuery('')
      setSectionFilter(null)
      setActiveComponentPage('secrets')
      // The name and the value BEFORE the counter: the effect that opens the
      // dialog runs on the counter and reads both as they stand then.
      setNewSecretName(name ?? '')
      // A caller without a value clears the last one rather than leaving it
      // to be picked up by a request that never carried it — the previous
      // person's secret must not appear in this person's form.
      setNewSecretValue(value ?? '')
      setNewSecretRequest((n) => n + 1)
    },
    openPage(id: string): void {
      // Same reason as newConnection: an active search or section filter
      // hides the page the request is addressed to.
      setSearchQuery('')
      setSectionFilter(null)
      setActiveComponentPage(id)
    },
    ready(): Promise<void> {
      return readyPromise
    },
  }

  // eslint-disable-next-line solid/reactivity
  if (props.ref) {
    // eslint-disable-next-line solid/reactivity
    props.ref.current = handle
  }

  // ── Search scoring ─────────────────────────────────────────────────

  // Localisation (nocx-dej6.2): the wire ships the minted key beside the
  // English prose, and every visible string a declaration owns resolves
  // through the key first. The prose remains the fallback, which is what a
  // payload from before the keys existed — or a locale with no entry yet —
  // renders. The label helper is also the owner of the ONE translated
  // spelling: toasts, aria-labels, the search and the reset affordance all
  // read it rather than `decl.label` directly.
  function declLabel(decl: Declaration): string {
    return t(decl.labelKey ?? '', decl.label)
  }

  /** The description's twin of declLabel. Empty stays empty: a description
   * the declaration does not carry is absent, not untranslated. */
  function declDescription(decl: Declaration): string {
    return t(decl.descriptionKey ?? '', decl.description)
  }

  /** One option's label, through its minted settings.<key>.option.<value>
   * key with the wire's English label as the fallback. */
  function optionLabel(option: { label: string; labelKey?: string }): string {
    return t(option.labelKey ?? '', option.label)
  }

  function searchScore(decl: Declaration, query: string): number {
    const q = query.toLowerCase()
    // Match BOTH spellings: the English prose (so the words already in the
    // person's head still find the row) and the active-locale string (so a
    // person reading Russian finds it in Russian). An either-side match is
    // one hit, not two.
    const label = `${decl.label}\n${declLabel(decl)}`
    const description = `${decl.description}\n${declDescription(decl)}`
    if (label.toLowerCase() === q || decl.key.toLowerCase() === q) return 2
    if (label.toLowerCase().includes(q)) return 1
    if (description.toLowerCase().includes(q)) return 1
    if (decl.section.toLowerCase().includes(q)) return 1
    if (decl.key.toLowerCase().includes(q)) return 1
    if (decl.options) {
      for (const opt of decl.options) {
        const optText = `${opt.label}\n${optionLabel(opt)}`
        if (optText.toLowerCase().includes(q) || opt.value.toLowerCase().includes(q)) return 1
      }
    }
    return 0
  }

  // ── Value helpers ──────────────────────────────────────────────────

  function effectiveValue(key: string): unknown {
    if (key in draftValues) return draftValues[key]
    return values[key]
  }

  /**
   * Has the user actually changed this setting away from its default?
   *
   * The single answer behind the row marker, the rail counts, the Modified-only
   * filter and whether Reset is offered — they were four reads of the raw
   * override set, which is why picking a value, changing your mind and picking
   * the default again left the row flagged as modified with a Reset that would
   * change nothing.
   */
  function isModified(decl: Declaration): boolean {
    return isSettingModified(overridden(), decl.key, effectiveValue(decl.key), decl.default)
  }

  function displayValue(value: unknown, decl: Declaration): string {
    const def = decl.default

    if (decl.control === 'number') {
      if (typeof value === 'number' && !isNaN(value)) return String(value)
      if (typeof def === 'number' && !isNaN(def)) {
        if (value !== undefined && value !== null) {
          log.warn('nocx: unexpected type for setting', {
            key: decl.key,
            got: typeof value,
            expected: 'number',
          })
        }
        return String(def)
      }
      if (value !== undefined && value !== null) {
        log.warn('nocx: unusable value and default for setting', {
          key: decl.key,
          got: typeof value,
          defaultType: typeof def,
        })
      }
      return '0'
    }

    if (typeof value === 'string') return value
    if (typeof def === 'string') {
      if (value !== undefined && value !== null) {
        log.warn('nocx: unexpected type for setting', {
          key: decl.key,
          got: typeof value,
          expected: 'string',
        })
      }
      return def
    }
    if (value !== undefined && value !== null) {
      log.warn('nocx: unusable value and default for setting', {
        key: decl.key,
        got: typeof value,
        defaultType: typeof def,
      })
    }
    return ''
  }

  // ── Render helpers ─────────────────────────────────────────────────

  // ── Sub-components ─────────────────────────────────────────────────

  /**
   * The reset affordance for one setting.
   *
   * There used to be a "Customized"/"Default" badge beside the control as well.
   * It is gone: "Default" was printed on every untouched row, which is the
   * overwhelmingly common case, and "Customized" said nothing that the Reset
   * button beside it did not already say. What a changed row now carries is a
   * dot on its label (`.ui-settings-row--modified`) — scannable down the
   * column, and out of the control's way.
   *
   * The affordance itself is an icon at the right end of the row, in a gutter the
   * row reserves whether or not it is showing one. It used to be a full "Reset to
   * default" button sitting directly BELOW the control — which is where the
   * pointer already is after operating that control, so the two were one slip
   * apart. Sideways with a gap costs the same pixels and is not on that path.
   * Icon-only, so `ariaLabel` is not optional; `title` carries the same words the
   * button used to spell out.
   */
  function ProvenanceBadge(props: { decl: Declaration }) {
    // eslint-disable-next-line solid/reactivity
    const decl = props.decl
    const decision = () =>
      isModified(decl)
        ? canResetSetting(overridden(), decl.key)
        : ({ canReset: false, reason: 'notOverridden' } as const)

    // The SLOT is unconditional and the icon inside it is not. With the `Show`
    // around the span, the slot itself came and went and the control shifted
    // sideways the moment a value changed — the control moving as a side effect
    // of being used, which is the same defect the modified dot had on the label
    // side. Its width is reserved in settings.css.
    return (
      <span class="ui-settings-provenance">
        <Show when={decl.default !== undefined && decision().canReset}>
          <IconButton
            size="xs"
            ariaLabel={'Reset "' + declLabel(decl) + '" to default'}
            title={t('settings.reset.title', 'Reset to default')}
            onClick={() => void resetSetting(decl.key)}
          >
            <ResetIcon />
          </IconButton>
        </Show>
      </span>
    )
  }

  /**
   * One cell of a routing matrix: the switch, and the reset affordance every
   * other setting has.
   *
   * The switch's accessible name is the declaration's own label — the whole
   * cell name ("A program asked for a notification → OS banner"), not the
   * column it sits under. The headers say WHERE a control is; a screen-reader
   * user who lands on the switch itself must still hear what it does, and
   * "banner" alone is not that.
   *
   * The declaration's description does not become a line of prose here — ten
   * of them in a list is the shape this task exists to replace — but it is not
   * thrown away either: it is the cell's `title`, which is the kit's tooltip
   * (ADR-0014).
   */
  function MatrixCell(props: { decl: Declaration }) {
    // eslint-disable-next-line solid/reactivity
    const decl = props.decl
    const eff = () => effectiveValue(decl.key)
    return (
      <div
        class="ui-settings-matrix-cell"
        id={keyToDomId(decl.key)}
        data-key={decl.key}
        title={declDescription(decl) || undefined}
      >
        <Checkbox
          variant="switch"
          checked={!!eff()}
          ariaLabel={declLabel(decl)}
          onChange={(c) => saveSetting(decl.key, c)}
        />
        <ProvenanceBadge decl={decl} />
      </div>
    )
  }

  /**
   * The matrix a section's cells collapse into.
   *
   * Nothing here names a kind or a channel: the axes arrive from
   * `sectionBlocks`, which reads them out of the declaration keys, so a kind
   * the backend adds gets its row with no edit in this file. The only thing
   * this function knows is how to turn "which cells match the search" into
   * "which rows and columns are on screen".
   *
   * A search hides an axis rather than removing it (ToggleMatrix's contract),
   * and hides the matrix WHOLE when no cell survives — a table of headers with
   * nothing under them says a control exists where none is showing.
   */
  function MatrixBlock(props: { matrix: SettingsMatrix; section: string }) {
    // eslint-disable-next-line solid/reactivity
    const matrix = props.matrix
    const cellVisible = (rowId: string, columnId: string): boolean => {
      const decl = matrix.cell(rowId, columnId)
      return decl !== undefined && visibleKeys().has(decl.key)
    }
    // The predicates read only the id: the kit's axis and the domain's axis
    // are different shapes now (the domain holds a key, the kit a resolved
    // label), and geometry is all these two questions are about.
    const rowHidden = (row: { id: string }) =>
      !matrix.columns.some((c) => cellVisible(row.id, c.id))
    const columnHidden = (column: { id: string }) =>
      !matrix.rows.some((r) => cellVisible(r.id, column.id))
    const empty = () => !matrix.rows.some((r) => !rowHidden(r))

    return (
      <div class="ui-settings-matrix" classList={{ 'st-vis-hidden': empty() }}>
        <ToggleMatrix
          ariaLabel={props.section}
          /* The axes are the domain's ids and keys; the WORDS are resolved
             here, at render, so a language switch reaches the headers. */
          rows={matrix.rows.map((row) => ({ id: row.id, label: t(row.labelKey, row.english) }))}
          columns={matrix.columns.map((column) => ({
            id: column.id,
            label: t(column.labelKey, column.english),
          }))}
          rowHidden={rowHidden}
          columnHidden={columnHidden}
          renderCell={(row, column) => {
            const decl = matrix.cell(row.id, column.id)
            return decl === undefined ? null : <MatrixCell decl={decl} />
          }}
        />
      </div>
    )
  }

  function SettingRow(props: { decl: Declaration; visible: boolean }) {
    // eslint-disable-next-line solid/reactivity
    const decl = props.decl
    const eff = () => effectiveValue(decl.key)
    // The number this row shows, for the two consumers that reason about
    // bounds. Guarded by the control kind: displayValue coerces to a string
    // and warns when it can find neither a usable value nor a usable
    // default, which is exactly what a boolean looks like to it — so
    // calling it for every row filled the console with "unusable value and
    // default for setting history.enabled, got boolean, defaultType
    // boolean". NaN for a row that is not a number; every caller of a range
    // check treats NaN as "no opinion".
    const numeric = () => (decl.control === 'number' ? Number(displayValue(eff(), decl)) : NaN)
    // The text this row shows, for the length caption and its error. Empty
    // for a row that is not text, for the same reason numeric() is NaN
    // there: displayValue warns when it can find neither a usable value nor
    // a usable default, which is what a boolean looks like to it.
    const textValue = () => (decl.control === 'text' ? displayValue(eff(), decl) : '')
    // The value a slider drag is passing through, before it is committed.
    // Null whenever nothing is being dragged, which is every other control.
    const [dragValue, setDragValue] = createSignal<number | null>(null)
    const showBreadcrumb = () => isSearching() && sectionFilter() === null
    // A row is two elements and one name. The row itself is addressed by deep
    // links and `scrollToKey`, and the control inside it is what Field's label
    // has to name. They cannot share an id, and the label must point at the
    // second one: `for` resolves against LABELABLE elements only, so pointing
    // it at the row's <div> — which is what this did — bound the label to
    // nothing and left every select and text field on this screen announced as
    // unnamed. Field's contract is that the control inside wears `for`'s id.
    const rowId = keyToDomId(decl.key)
    const controlId = `${rowId}-control`

    return (
      <div
        class="ui-settings-row"
        id={rowId}
        data-key={decl.key}
        classList={{
          'st-vis-hidden': !props.visible,
          'ui-settings-row--modified': isModified(decl),
        }}
      >
        <Field
          for={controlId}
          label={declLabel(decl)}
          labelMarker={
            // Always rendered, coloured only when modified. Under a `Show` the
            // dot's 6px box and its margin entered the flow the moment a value
            // was changed, so the label jumped 14px sideways — the row moved to
            // report that it had not moved. Reserving the space costs nothing on
            // an unmodified row and keeps the labels in one column.
            <span
              class="ui-settings-modified-dot"
              data-modified={isModified(decl) ? 'true' : undefined}
              aria-hidden="true"
            />
          }
          description={declDescription(decl) || undefined}
          orientation="horizontal"
          labelAdornment={
            // The storage-class tag (Public / Private / Secret) used to sit here.
            // It is gone: nothing in the product consulted `dataClass` — export
            // eligibility is decided by the control kind in Registry.GetSnapshot,
            // not by the class — so the tag printed one of three words on every
            // row with no consequence attached to any of them.
            <Show when={showBreadcrumb()}>
              <span class="ui-settings-breadcrumb">{decl.section}</span>
            </Show>
          }
        >
          {/* One line: the control and its reset affordance, side by side. The
              wrapper is the surface's own, so the reset sits level with the
              control without the surface reaching into Field's column. */}
          <div class="ui-settings-control-line">
            <Show when={decl.control === 'toggle'}>
              <Checkbox
                variant="switch"
                checked={!!eff()}
                ariaLabel={declLabel(decl)}
                onChange={(c) => saveSetting(decl.key, c)}
              />
            </Show>

            <Show when={decl.control === 'text'}>
              {/* multiline is a VARIANT of the same kit component, declared
                  by the setting (Declaration.multiline) — the kit answers
                  "a paragraph rather than a value" with a prop and has no
                  second component, so neither does this. The caption is the
                  declared bound, permanently on screen: the criterion is
                  that a length limit is stated, never discovered by losing
                  text to it. */}
              <TextField
                id={controlId}
                multiline={decl.multiline === true}
                // A setting's paragraph is always prose. The kit's default
                // is verbatim because its first caller pastes a private
                // key; nothing on this screen ever does — a secret-class
                // setting is a `secret` control, not a text one.
                wrap
                value={textValue()}
                caption={textLengthCaption(decl, textValue(), COPY)}
                captionAlign="end"
                error={textLengthError(decl, textValue(), COPY)}
                onInput={(v) => void saveSetting(decl.key, v)}
              />
            </Show>

            {/* The number control has two shapes, chosen by the declaration
                (Declaration.slider) exactly as `text` chooses multiline: the
                value, its bounds, its unit and its refusals are the same in
                both, and only the affordance differs. A slider for a
                magnitude judged by eye, a field for a bound somebody types
                deliberately. */}
            <Show when={decl.control === 'number' && decl.slider === true}>
              {/* While the pointer is down the row shows the number the drag
                  is on, and nothing is written; the save happens once, on
                  release. A drag passes through every value between its ends
                  and none of them was chosen — writing each one made the
                  settings revision tick sixty times a second, and every
                  client refetched the whole snapshot for each tick. */}
              <Slider
                value={dragValue() ?? numeric()}
                min={decl.min ?? 0}
                max={decl.max ?? 100}
                unit={unitLabel(decl.unit, dragValue() ?? numeric(), COPY)}
                ariaLabel={declLabel(decl)}
                onInput={setDragValue}
                onCommit={(n) => {
                  setDragValue(null)
                  void saveSetting(decl.key, n)
                }}
              />
            </Show>

            <Show when={decl.control === 'number' && decl.slider !== true}>
              <TextField
                id={controlId}
                type="number"
                value={displayValue(eff(), decl)}
                min={decl.min}
                max={decl.max}
                unit={unitLabel(decl.unit, numeric(), COPY)}
                caption={numberRangeCaption(decl, numeric(), COPY)}
                captionAlign="end"
                error={numberRangeError(decl, numeric(), COPY)}
                onInput={(v) => {
                  const n = Number(v)
                  void saveSetting(decl.key, isNaN(n) ? Number(displayValue(eff(), decl)) : n)
                }}
              />
            </Show>

            <Show when={decl.control === 'select'}>
              <Select
                id={controlId}
                value={displayValue(eff(), decl)}
                onChange={(v) => void saveSetting(decl.key, v)}
                options={(decl.options ?? []).map((opt) => ({
                  value: opt.value,
                  label: optionLabel(opt),
                }))}
              />
            </Show>

            <ProvenanceBadge decl={decl} />
          </div>
        </Field>
      </div>
    )
  }

  // ── Main render ────────────────────────────────────────────────────

  return (
    <Page
      class="ui-settings"
      onKeyDown={handleKeydown}
      title={t('settings.title', 'Settings')}
      titleHidden
      leading={
        <div class="ui-settings-rail">
          {/* ONE search box (nocx-x6w9) — only in the rail. */}
          <div class="ui-settings-search">
            <SearchField
              value={searchQuery()}
              onInput={handleSearchInput}
              placeholder={t('settings.search.ph', 'Search settings…')}
              ariaLabel={t('settings.search.aria', 'Search settings')}
            />
          </div>

          {/* ONE modified-only filter (nocx-x6w9) — only in the rail. */}
          <div class="ui-settings-filter">
            <Checkbox
              checked={modifiedOnly()}
              onChange={(c) => {
                setModifiedOnly(c)
              }}
              label={t('settings.modified.label', 'Modified')}
            />
            <Show when={modifiedCount() > 0}>
              <Badge tone="warning">{String(modifiedCount())}</Badge>
            </Show>
          </div>

          {/* The grouped rail is kit work (nocx-dgsp): the surface places it
              and never repaints it. Grouping comes from the Go-declared
              catalogue in the settings.describe snapshot, resolved per page
              by railItems. It renders only once the catalogue has arrived —
              the guard refuses an empty catalogue with named pages. */}
          <Show when={loadState() === 'ready'}>
            <GroupedRail
              label={t('settings.sections.aria', 'Settings sections')}
              groups={groups().map((g) => ({
                id: g.id,
                title: g.key ? t(g.key, g.title) : g.title,
                order: g.order,
              }))}
              items={railItems()}
            />
          </Show>
        </div>
      }
      scrollerRef={(h) => {
        scrollerHandle = h
      }}
      scrollMode={scrollMode()}
    >
      {/* A component page takes over the body when active. Resolved through
            the registry rather than a chain of id comparisons, so adding a
            page is one registry entry. */}
      {/* `keyed` is load-bearing: a plain Show only re-runs its callback
            when `when` crosses falsy→truthy, so switching Export → Connections
            (truthy → different truthy) left the previous page on screen.
            Keying re-creates the subtree whenever the page identity changes. */}
      <Show when={activePage()} keyed>
        {(page) => (
          <>
            {/* The section this page OWNS, above the content it governs.
                A component page with settings of its own used to have two
                choices, and both were wrong: leave the declarations to mint
                a rail row of their own, or stop declaring them and lose
                search, the
                modified dot and backup with them. Owning the section keeps
                the declaration exactly where it was and moves only where it
                renders. Same SettingRow as the generated body, so a switch
                looks and behaves the same on either side. */}
            <Show when={page.ownsSection}>
              {(section) => (
                <PageSection
                  id={'st-section-' + encodeURIComponent(section())}
                  title={sectionTitle(section())}
                  divided
                >
                  <For each={declarations().filter((d) => d.section === section())}>
                    {(decl) => <SettingRow decl={decl} visible={visibleKeys().has(decl.key)} />}
                  </For>
                </PageSection>
              )}
            </Show>
            {page.renderContent()}
          </>
        )}
      </Show>

      {/* Generated settings sections — hidden when a component page is active. */}
      <Show when={activeComponentPage() === null}>
        <Show when={loadState() === 'loading'}>
          <div class="ui-settings-status ui-settings-loading">
            {t('settings.loading', 'Loading settings…')}
          </div>
        </Show>

        <Show when={loadState() === 'failed'}>
          <div class="ui-settings-status ui-settings-failed">
            <span>{t('settings.loadFailed', 'Failed to load settings.')}</span>
            <Button variant="default" onClick={() => void refresh()}>
              {t('settings.retry', 'Retry')}
            </Button>
          </div>
        </Show>

        <Show
          when={
            loadState() === 'ready' &&
            filteredDeclarations().length === 0 &&
            declarations().length > 0
          }
        >
          <div class="ui-settings-status ui-settings-nomatch">
            {t('settings.nomatch', 'No settings match your search.')}
          </div>
        </Show>

        {/* The sections with something to show, and no others — see
            visibleSections. Within one of them, search still hides
            individual rows via `st-vis-hidden`. */}
        <Show when={loadState() === 'ready'}>
          <For each={visibleSections()}>
            {(section) => {
              const sectionDecls = () => declarations().filter((d) => d.section === section)
              // No `sectionVisible` here any more: whether a section shows
              // at all is `visibleSections`' question and only its
              // (nocx-avogl.4). A second predicate saying the same thing is
              // how the two come to disagree.
              // Memoised, not recomputed per read: the axes are objects, and
              // `For` keys by reference, so a fresh set on every render would
              // dispose and rebuild every control in the grid each time the
              // search box changed. This recomputes only when the backend's
              // declarations do.
              const blocks = createMemo(() => sectionBlocks(sectionDecls()))
              return (
                <PageSection
                  id={'st-section-' + encodeURIComponent(section)}
                  title={sectionTitle(section)}
                  divided
                >
                  {/* The animal itself, above the controls that govern it.
                      It runs the real overlay over a mock scrollback rather
                      than showing a picture: size, colour, gait and the
                      reaction to a command are the same code answering the
                      same settings, so the preview cannot flatter what it
                      previews. */}
                  <Show when={section === PETS_SECTION}>
                    <PetPreview />
                  </Show>
                  {/* The degrade notice, above the controls it
                      contradicts. A kit StatusCard, placed and never
                      repainted: a state plus what to do about it is
                      exactly what it is for, and hand-rolling a
                      coloured div here is the defect two epics spent
                      themselves unwinding (ui/README.md). */}
                  <Show when={section === HISTORY_SECTION && historyNotice() !== null}>
                    <StatusCard
                      tone="warning"
                      title={historyNotice()!.title}
                      description={historyNotice()!.description}
                    />
                  </Show>
                  {/* The checkout sweep's degrade (nocx-xn63t.1.6), above
                      the control it contradicts: with the record unwired
                      the period below governs nothing, and the person is
                      entitled to see that. Same kit StatusCard, placed and
                      never repainted. */}
                  <Show when={section === WORKTREES_SECTION && checkoutsNotice() !== null}>
                    <StatusCard
                      tone="warning"
                      title={checkoutsNotice()!.title}
                      description={checkoutsNotice()!.description}
                    />
                  </Show>
                  {/* `neutral` and unlike the degrade above: nothing is
                      broken and nothing needs fixing. It is a
                      consequence of the switches below, chosen by the
                      person who set them, and they are entitled to know
                      their sessions stop when the window closes — which is
                      otherwise only visible as a terminal that mysteriously
                      went quiet. */}
                  <Show when={section === HISTORY_SECTION && detachedNotice() !== null}>
                    <StatusCard
                      tone="neutral"
                      title={detachedNotice()!.title}
                      description={detachedNotice()!.description}
                    />
                  </Show>
                  <Show
                    when={section === INSTRUCTIONS_SECTION}
                    fallback={
                      /* One block per declaration, except that a section's
                         routing cells collapse into a single matrix at the
                         position of the first of them (sectionBlocks). Every
                         section without cells comes through unchanged. */
                      <For each={blocks()}>
                        {(block) => {
                          // Branched outside the JSX rather than in it: a
                          // block's kind is fixed for the life of the block,
                          // so there is nothing here for a `Show` to react to.
                          if (block.kind === 'matrix') {
                            return <MatrixBlock matrix={block.matrix} section={section} />
                          }
                          const decl = block.decl
                          return <SettingRow decl={decl} visible={visibleKeys().has(decl.key)} />
                        }}
                      </For>
                    }
                  >
                    <>
                      <Section title={t('settings.added.title', 'Your instructions')} divided>
                        <For each={sectionDecls()}>
                          {(decl) => (
                            <SettingRow decl={decl} visible={visibleKeys().has(decl.key)} />
                          )}
                        </For>
                      </Section>
                      {/* The prompt artifact is generated from the Go renderer
                          and contains placeholders instead of any focused pane
                          facts. It is REFERENCE, and it used to sit above the
                          person's own field as a page-sized read-only block —
                          moving the thing they came to edit below the first
                          screen. Closed, under their instructions. */}
                      <Section
                        id="settings-system-prompt"
                        title={t('settings.prompt.title', 'Built-in system prompt')}
                        collapsible
                        open={promptOpen()}
                        onToggle={() => setPromptOpen(!promptOpen())}
                      >
                        <CodeBlock ariaLabel={t('settings.prompt.aria', 'nocx system prompt')}>
                          {systemPromptText}
                        </CodeBlock>
                      </Section>
                    </>
                  </Show>
                </PageSection>
              )
            }}
          </For>
        </Show>
      </Show>
    </Page>
  )
}
