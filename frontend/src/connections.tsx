/**
 * ConnectionsView — Solid component for the connections manager.
 *
 * Full-width connection list with dialog-based editing (wave 6).
 * Spec §5 of the connection manager design: nothing hidden, nothing asked twice.
 *
 * Pattern follows the manager surfaces: full-width list, editing in a Dialog.
 * Tabby import moved to Export / Backup / Import section.
 */
import {
  For,
  Show,
  createSignal,
  createMemo,
  createEffect,
  on,
  onMount,
  onCleanup,
  untrack,
  type JSX,
} from 'solid-js'
import { Button } from './ui/button'
import { TextField } from './ui/text-field'
import { Checkbox } from './ui/checkbox'
import { Select, type SelectOption } from './ui/select'
import { EditableRowList } from './ui/row-list'
import { Dialog, showConfirm } from './ui/dialog'
import { confirmLabels } from './i18n/kit-labels'
import { Radio } from './ui/radio'
import { Section } from './ui/section'
import { Caption } from './ui/caption'
import { Stack } from './ui/stack'
import { Tabs } from './ui/tabs'
import type { FootprintClient } from './footprint-client'
import { FootprintSection } from './footprint-section'
import { t, tPlural } from './i18n/locale-model'
import { EmptyState } from './ui/empty-state'
import { StatusCard } from './ui/status-card'
import { Field } from './ui/field'
import { FileInput } from './ui/file-input'
import { Badge } from './ui/badge'
import { IconButton } from './ui/icon-button'
import { CollectionView } from './ui/collection-view'
import { RecordRow } from './ui/record-row'
import {
  DEFAULT_KEY_MODE,
  KeyMaterialInput,
  KeyPassphrasePrompt,
  suppliesMaterial,
} from './key-material-input'
import type { KeyInputMode } from './key-material-input'
import type { DialogClient } from './dialog-client'
import {
  CheckCircleIcon,
  ChevronDownIcon,
  CopyIcon,
  PencilIcon,
  PlugIcon,
  TrashIcon,
} from './ui/icons'
import { createFormValidation, hostname, port as portRule, combine } from './ui/validation'
import { createSubmitGate } from './ui/submit-gate'
import type {
  SSHProfile,
  ProfileGroup,
  AuthMode,
  SSHAliasEntry,
  TreeNode,
  EffectiveProfileDTO,
  FieldSourceDTO,
  SessionStatus,
  ProbeOutcome,
  ConnectionTestResult,
  GroupImpactResponse,
  SSHConfigPathResult,
  TabbyPreviewResponse,
  ForwardSpec,
  ForwardDirection,
} from './profiles'
import { ProfileClient, buildGroupTree, parseQuickConnect, describeHostAuth } from './profiles'
import {
  connectionTargetKey,
  findConnectionCollisions,
  uniqueProfileName,
} from './connection-collisions'
import { RpcError } from './dispatcher'
import { HostKeyDialog } from './host-key-dialog'
import { PasswordEditor } from './password-editor'
import type { VaultState } from './api/secret-text-field'
import type { SecretEntry, SecretPickerSource } from './ui/secret-picker'
import { AuthenticationEditor } from './authentication-editor'
import { log } from './log'
import { showToast } from './ui/toast'
import { VaultOperationCancelledError, type VaultController } from './vault'
import type { InventoryEntry, VaultClient } from './vault-client'
import type { HostMode } from './capability'

// ── Provenance helpers ───────────────────────────────────────────────────────

export function sourceLabel(source: FieldSourceDTO): string {
  switch (source.kind) {
    case 'profile':
      return 'set here'
    case 'group':
      return `from group ${source.label || source.id}`
    case 'sshConfig':
      return 'from ~/.ssh/config'
    case 'global':
      return 'from global defaults'
    case 'default':
      return 'default'
  }
}

// ── Secret naming (ADR-0016) ──────────────────────────────────────────────

/** What the secret is, in the generated name. A connection that stores a key
 *  and its passphrase produces two secrets for one login, and `root@host`
 *  twice is not a name — it is the same name written down twice. The kind
 *  badge tells them apart in the list; the NAME has to tell them apart
 *  everywhere else, starting with the picker that chooses between them. */
const SECRET_NAME_PREFIX = {
  password: 'Password for',
  'private-key': 'Key for',
  'key-passphrase': 'Passphrase for',
} as const

type GeneratedSecretKind = keyof typeof SECRET_NAME_PREFIX

// The generated display name for a secret saved on a connection: derived from
// what it is plus host and user — never from any secret material. Falls back
// to the bare login when neither is known, and to the kind alone when nothing
// is: a name is what the user reads, so it is never empty.
function generatedSecretName(
  kind: GeneratedSecretKind,
  user: string | undefined,
  host: string | undefined,
): string {
  return secretNameFor(kind, loginLabel(user, host))
}

/** `root@host`, or whichever half is known. The subject a generated name is
 *  about — and what the passphrase prompt calls the key it is asking for,
 *  which is a different thing from what it calls the secret it stores. */
function loginLabel(user: string | undefined, host: string | undefined): string {
  const u = (user ?? '').trim()
  const h = (host ?? '').trim()
  return u && h ? `${u}@${h}` : u || h
}

/** The same naming for a subject that is already a label — a group's defaults
 *  name their secret, not a login. Never empty: a nameless row cannot be
 *  told from another nameless row. */
function secretNameFor(kind: GeneratedSecretKind, subject: string): string {
  const s = subject.trim()
  return s ? `${SECRET_NAME_PREFIX[kind]} ${s}` : SECRET_NAME_PREFIX[kind].replace(' for', '')
}
// ── Probe outcome helpers ────────────────────────────────────────────────────

// The offered host-key evidence from connections.test, as the renderer shows
// it and echoes it back to connections.trustHostKey. A host key is public
// material (ADR-0011 §3), so it may cross the wire and be displayed.
type HostKeyEvidence = NonNullable<ConnectionTestResult['hostKey']>

function probeOutcomeLabel(outcome: ProbeOutcome): string {
  switch (outcome) {
    case 'accepted':
      return t('connections.probe.accepted', 'Accepted')
    case 'rejected':
      return t('connections.probe.rejected', 'Rejected')
    case 'unreachable':
      return t('connections.probe.unreachable', 'Unreachable')
    case 'host-key-unknown':
      // First contact is routine; the words must not borrow the alarm that
      // belongs to a changed key (nocx-6v1p).
      return t('connections.probe.hostKeyUnknown', 'Unknown host key')
    case 'host-key-changed':
      return t('connections.probe.hostKeyChanged', 'Host key changed')
    case 'needs-interactive':
      return t('connections.probe.needsInteractive', 'Needs interactive auth')
  }
}

// ── Save route decision (pure, tested directly) ─────────────────────────────

/** Describes how to save an existing profile for a given set of dirty fields. */
export type SaveRoute =
  { kind: 'noop' } | { kind: 'update' } | { kind: 'patch'; patchSet: Record<string, unknown> }

/**
 * Decide the save route for an existing profile given its dirty fields.
 *
 * When host or name are dirty, the full profile must go through
 * profiles.update because neither field is in the backend's
 * PatchPathAllowed set. When only options fields are dirty, send
 * just those fields through profiles.patch without pre-filtering:
 * the backend is the authority on what can be patched (nocx-fxs.1).
 *
 * Non-patchable fields: host (on SSHProfileOptions but not in
 * PatchPathAllowed), name (on Base).
 */
export function decideSaveRoute(profile: SSHProfile, dirty: ReadonlySet<string>): SaveRoute {
  if (dirty.size === 0) return { kind: 'noop' }

  const nonPatchable: Record<string, true> = { name: true, host: true, group: true, keyPath: true }
  const hasNonPatchable = [...dirty].some((f) => nonPatchable[f])

  if (hasNonPatchable) {
    return { kind: 'update' }
  }

  const patchSet: Record<string, unknown> = {}
  for (const field of dirty) {
    patchSet[`options.${field}`] = profile.options[field as keyof typeof profile.options]
  }

  return { kind: 'patch', patchSet }
}

// ── Stored forwards helpers (spec §8, D5) ─────────────────────────────────

/** The closed direction set a stored forward may carry (spec D4). */
const FORWARD_DIRECTIONS: ForwardDirection[] = ['local', 'remote', 'dynamic']

/** The closed portDiscovery modes, in display order (spec D3). */
const PORT_DISCOVERY_MODES = ['auto', 'ask', 'off'] as const

/** The closed host modes, in display order (spec §3.5, ADR-727g63tr), with
 *  honest labels: auto names a POLICY — nocx chooses at connect — and is not
 *  a report that this machine has no answer. The method and the machine's
 *  permission are separate facts (ADR-0105): choosing auto clears the saved
 *  method and leaves a prior helper grant untouched, so the copy never
 *  promises a new question. Script means scripts only, so the helper is never
 *  offered; raw adds nothing; helper allows the Tier-B binary, whose
 *  deployment the machine still has to permit at connect. auto leads because
 *  it is what a host nobody has answered is — the list starts where the user
 *  starts. */
const HOST_MODES: { value: HostMode; labelKey: string; labelFallback: string }[] = [
  {
    value: 'auto',
    labelKey: 'connections.mode.hostAuto',
    labelFallback: 'Auto — nocx chooses at connect',
  },
  {
    value: 'script',
    labelKey: 'connections.mode.desiredScript',
    labelFallback: 'Script — scripts only, never the helper',
  },
  {
    value: 'raw',
    labelKey: 'connections.mode.desiredRaw',
    labelFallback: 'Raw — no integration',
  },
  {
    value: 'helper',
    labelKey: 'connections.mode.desiredHelper',
    labelFallback: 'Helper — deploy the nocx binary',
  },
]

/** What the connection editor knows about the edited connection's HOST
 *  method (ADR-727g63tr decision 1), which is the states the mockup draws: a
 *  draft names no connection; an edited address has not been resolved yet; the
 *  lookup is in flight; it answered — and said whether the machine is known at
 *  all; or it failed. The value a person chooses is kept apart from the record
 *  that was read, because Save is what writes it (frames 1–4). */
type HostModeState =
  | { kind: 'draft' }
  | { kind: 'addressChanged' }
  | { kind: 'loading' }
  | { kind: 'ready'; stored: HostMode; hostKnown: boolean }
  | { kind: 'readFailed'; reason: string }

// THE HELPER-CONSENT CONTROL IS GONE (ADR-0105, nocx-1kejz.3), and this is
// where it used to be. It offered Unknown / Granted / Denied per saved
// connection under a hint promising "a Helper selection without granted
// consent behaves as raw" — a rule no decision applied, because consent to
// deploy a binary belongs to the MACHINE's host-key fingerprint (ADR-0034)
// and is answered at connect. A control that governs nothing is the surface
// the soft-degrade rule exists to forbid: a person set Granted and was asked
// anyway, or set nothing and believed the helper was blocked.
/**
 * Whether a stored forward's destination is a usable "host:port". The
 * backend's authority is net.SplitHostPort; this mirrors its acceptance
 * (host, then a numeric port 1–65535) so the editor never lets a row save
 * that the connect-time replay would reject.
 */
export function validForwardDestination(dest: string): boolean {
  const idx = dest.lastIndexOf(':')
  if (idx <= 0 || idx === dest.length - 1) return false
  const p = Number(dest.slice(idx + 1))
  return Number.isInteger(p) && p >= 1 && p <= 65535
}

/** The first invalid row in a forward list, or undefined when all rows are
 *  usable. Mirrors the backend's ValidForwards so the editor and the replay
 *  ask the same question. */
export function firstForwardError(rows: ForwardSpec[]): string | undefined {
  for (let i = 0; i < rows.length; i++) {
    const r = rows[i]
    if (!FORWARD_DIRECTIONS.includes(r.direction)) {
      return `${t('connections.forward.head', 'Forward')} ${i + 1}: ${t('connections.forward.unknownDirection', 'unknown direction')}`
    }
    if (r.direction === 'local' || r.direction === 'remote') {
      if (!r.destination)
        return `${t('connections.forward.head', 'Forward')} ${i + 1}: ${t('connections.forward.destinationRequired', 'destination is required for')} ${r.direction}${t('connections.forward.directionTail', '')}`
      if (!validForwardDestination(r.destination)) {
        return `${t('connections.forward.head', 'Forward')} ${i + 1}: ${t('connections.forward.destinationFormat', 'destination must be "host:port"')}`
      }
    }
    if (r.bindPort != null && (r.bindPort < 0 || r.bindPort > 65535)) {
      return `${t('connections.forward.head', 'Forward')} ${i + 1}: ${t('connections.forward.bindPortRange', 'bind port must be 0–65535')}`
    }
  }
  return undefined
}

// ── Import sources ───────────────────────────────────────────────────────────

/**
 * Where a batch of connections can come from.
 *
 * `sshConfig` reads the machine's own ~/.ssh/config and takes no file; Tabby
 * imports a file selected by the user.
 */
type ImportSource = 'sshConfig' | 'tabby'

// ── Props ────────────────────────────────────────────────────────────────────

export interface ConnectionsViewProps {
  client: ProfileClient
  vaultController?: VaultController
  /** Vault inventory for the secret pickers. Optional: the dev-web harness
   *  has no vault, and the pickers then offer nothing. */
  vaultClient?: VaultClient
  /** The one secret picker source (nocx-3o0ed.4) — the panel behind the
   *  password field's lock, the same one the endpoints page and the API
   *  workbench place. Absent in the dev-web harness and bare embeds; the
   *  field then has no lock, and a bound password still names its secret. */
  secretSource?: SecretPickerSource
  onConnect?: (profile: SSHProfile) => void
  /**
   * Monotonic counter — every increment opens a blank profile for editing, the
   * same state the "+ New connection" button produces. A counter rather than a
   * callback ref because the page may not be rendered when the request is made:
   * mounting with a non-zero value is itself the request, which is what makes
   * the palette work on a Settings tab that was not open yet.
   */
  newProfileRequest?: number
  /**
   * Open a SAVED connection's editor on its host-integration field. `seq`
   * makes two requests for the same connection two requests — the counter
   * shape `newProfileRequest` uses, carrying the identity this one needs.
   * The far helper axis's `host-settings` action is the only caller
   * (ADR-727g63tr decision 2).
   */
  editProfileRequest?: { id: string; seq: number } | null
  /**
   * Navigate from the Connections page to the Secrets page (in the same
   * Settings tab). The Connections page does not import SecretsSection —
   * it asks its parent to show it, and the parent decides how.
   */
  onNavigateToSecrets?: () => void
  /**
   * Native dialog capability (dialog.*). Absent in the dev-web harness and
   * in tests; the key input's Path mode then degrades to typing the path by
   * hand.
   */
  dialogClient?: DialogClient
  /**
   * The remote-footprint surface (nocx-mlm7 P10): what nocx wrote on which
   * host and the uninstall action. Absent in the dev-web harness and in
   * tests; the section then renders nothing rather than offering an
   * action that cannot run.
   */
  footprintClient?: FootprintClient
}

// ── Component ────────────────────────────────────────────────────────────────

/** `[user@]host[:port]` — a saved connection's address, written the way a
 *  person reads it. The port rides along only when it is not the one the
 *  backend assumes: `:22` on every row is a default restated until the rows
 *  look alike (ALX-3576 §2). */
function connectionAddress(options: SSHProfile['options']): string {
  const port = options.port
  return `${options.user ? `${options.user}@` : ''}${options.host}${
    port !== undefined && port > 0 && port !== 22 ? `:${port}` : ''
  }`
}

/** Where a live `~/.ssh/config` alias actually dials: the resolved HostName,
 *  which is the fact a person needs before saving a connection over it. */
function aliasAddress(alias: SSHAliasEntry): string {
  const port = alias.port
  return `${alias.user ? `${alias.user}@` : ''}${alias.hostName}${
    port !== undefined && port > 0 && port !== 22 ? `:${port}` : ''
  }`
}

function tabbyWarningText(warning: NonNullable<TabbyPreviewResponse['warnings']>[number]): string {
  switch (warning.reason) {
    case 'multiple-keys':
      return t('connections.preview.warning.multipleKeys', 'A connection can use one private key.')
    case 'vault-key':
      return t(
        'connections.preview.warning.vaultKey',
        'Tabby Vault private keys cannot be imported.',
      )
    case 'non-file-key':
      return t(
        'connections.preview.warning.nonFileKey',
        'Only local private key paths can be imported.',
      )
    case 'forward-description':
      return t(
        'connections.preview.warning.forwardDescription',
        'Forward descriptions cannot be imported.',
      )
    case 'forward-option':
      return t(
        'connections.preview.warning.forwardOption',
        'This forwarding option cannot be imported.',
      )
    case 'unsupported-option':
      return t('connections.preview.warning.unsupportedOption', 'This option cannot be imported.')
    case 'non-loopback-bind':
      return t(
        'connections.preview.warning.nonLoopbackBind',
        'This forward will listen on {address}. Other devices may be able to connect.',
        { address: warning.address ?? '' },
      )
    case 'zero-keepalive':
      return t(
        'connections.preview.warning.zeroKeepalive',
        'Helper connections use the nocx keepalive interval when Tabby sets it to zero.',
      )
  }
}

function tabbySkippedReason(
  reason: NonNullable<TabbyPreviewResponse['skippedSecrets']>[number]['reason'],
): string {
  switch (reason) {
    case 'unreadable-value':
      return t('connections.preview.skip.unreadable', 'Unreadable value')
    case 'missing-host':
      return t('connections.preview.skip.missingHost', 'Missing host')
    case 'missing-hash':
      return t('connections.preview.skip.missingHash', 'Missing key fingerprint')
    case 'unhandled-type':
      return t('connections.preview.skip.unhandledType', 'Unsupported secret type')
  }
}

/**
 * What deleting this group does to everything else, in the product's words and
 * from the typed fields the backend sends.
 *
 * The backend also sends `reason`, and it is prose about HOW the evaluator
 * chose the action — "group has no children" — not what the person is agreeing
 * to. Rendered raw it read as an English statement about the wrong fact on a
 * dialog whose every other word was Russian (ALX-3739).
 *
 * The sentences below are the real behaviour, which the earlier version of
 * this function got wrong: a group with no subgroups is not refused, it is
 * deleted with its children promoted (`internal/transport/ws_groups.go`,
 * `internal/profile/store.go`). `refuse` is a different case entirely, and it
 * has no count to speak of — see the dialog.
 *
 * Three states, all from the typed counts:
 *
 * - nothing moves and no connection's settings change. The sentence says what
 *   CHANGES rather than calling the group empty, because a group holding
 *   connections but no inheritable defaults lands here too;
 * - no subgroup, but connections are affected: the group is a leaf, and they
 *   are listed under "Affected Connections";
 * - subgroups move to the top level, in the Russian plural form.
 */
function deleteImpactSentence(subgroups: number, affectedConnections: number): string {
  if (subgroups === 0 && affectedConnections === 0) {
    return t(
      'connections.delete.impactNone',
      'No subgroup moves, and no connection\u2019s settings change.',
    )
  }
  if (subgroups === 0) {
    return t('connections.delete.noSubgroups', 'This group has no subgroups.')
  }
  return tPlural(
    'connections.delete.subgroupsPromoted',
    subgroups,
    '{count} subgroups move to the top level.',
  )
}

export function ConnectionsView(props: ConnectionsViewProps) {
  // ── Data state ──────────────────────────────────────────────────────────
  const [profiles, setProfiles] = createSignal<SSHProfile[]>([])
  const [groups, setGroups] = createSignal<ProfileGroup[]>([])
  /** The vault inventory for the secret pickers (ADR-0017). Empty when the
   *  vault is sealed or absent (dev harness). */
  const [secretRows, setSecretRows] = createSignal<InventoryEntry[]>([])

  /** The pickers only ever offer live vault data: while the vault is sealed
   *  or uninitialized, stale rows from an earlier load must not be offered.
   *  Without a controller there is no status to read — trust the loaded
   *  rows, exactly as loadAll does without one. */
  const vaultOffersSecrets = createMemo(() => {
    const state = props.vaultController?.status()?.state
    return state === undefined || state === 'unsealed'
  })

  // ── Selection / dialog state ─────────────────────────────────────────────
  const [editing, setEditing] = createSignal<SSHProfile | null>(null)
  const [addMore, setAddMore] = createSignal(false)
  const [dialogOpen, setDialogOpen] = createSignal(false)
  /** The HOST method field's state, the value a person has chosen, and the
   *  reason a Save could not write it. None is a profile field: the record is
   *  the host's (ADR-727g63tr decision 1), read when the editor opens and
   *  written by Save, so `setOption` and the dirty tracking never see them. */
  const [hostModeState, setHostModeState] = createSignal<HostModeState>({ kind: 'draft' })
  const [hostModeChoice, setHostModeChoice] = createSignal<HostMode>('auto')
  const [hostModeWriteError, setHostModeWriteError] = createSignal<string | undefined>(undefined)
  /** Every asynchronous editor continuation belongs to the opening that started
   * it and may change editor state only while that opening is live. Human
   * outcomes of submitted operations may outlive the opening and name their
   * submitted host or profile; list updates remain keyed by profile id. */
  interface EditorOpening {
    signal: AbortSignal
    pendingMints: Set<Promise<SecretEntry | undefined>>
    settlePasswordAsk?: (entry: SecretEntry | undefined) => void
    hostModeRequest: number
    preview?: { ready: boolean; completion: Promise<boolean> }
    moveImpact?: Promise<GroupImpactResponse>
    keyModePicked?: boolean
    /** Successful creates in this Add more series, including replies newer than the list. */
    confirmedCopies?: readonly SSHProfile[]
    /** The CREATE this opening is running, or undefined when none is. A second
     *  press joins it rather than starting a second one: the whole operation
     *  belongs to the press that started it, and a new connection exists once.
     *  An update keeps its own concurrency — two Saves for one saved profile
     *  are two writes, ordered by the stale-answer rules below. */
    creating?: Promise<void>
  }
  let opening: EditorOpening | null = null
  let abortOpening: (() => void) | undefined
  const beginOpening = (confirmedCopies?: readonly SSHProfile[]): EditorOpening => {
    abortOpening?.()
    opening?.settlePasswordAsk?.(undefined)
    const controller = new AbortController()
    abortOpening = () => controller.abort()
    setAddMore(false)
    opening = {
      signal: controller.signal,
      pendingMints: new Set(),
      hostModeRequest: 0,
      confirmedCopies,
    }
    return opening
  }
  function whileOpen(owner: EditorOpening, effect: () => void): void {
    if (opening === owner && !owner.signal.aborted) effect()
  }
  const [profilePasswordOpen, setProfilePasswordOpen] = createSignal(false)
  /** The literal a person has typed into a password field and not yet stored.
   *  Two fields, two drafts: the profile editor's and the group defaults'.
   *  A stored value stops being a draft the moment its row is bound — the
   *  field then holds the reference instead (authentication-editor.tsx). */
  const [profilePasswordValue, setProfilePasswordValue] = createSignal('')
  const [groupPasswordDraft, setGroupPasswordDraft] = createSignal('')
  /**
   * Row handles minted in THIS editor session, mapped to the display name
   * they were stored under. The inventory cannot know about a mint until it
   * is reloaded, but the name is decided at mint time (ADR-0016: the secret
   * owns its name; secrets.savePassword stores the requested name unchanged),
   * so the surface can trust the binding it just made instead of waiting for
   * a round trip. Cleared when the dialog closes, with the draft it belongs
   * to (W3).
   */
  const [mintedPasswordNames, setMintedPasswordNames] = createSignal<Map<string, string>>(new Map())
  const [passphraseAsk, setPassphraseAsk] = createSignal<{
    keyRow: string
    keyName: string
    passphraseName: string
    resolve: (outcome: { saved: boolean; row?: string }) => void
  } | null>(null)
  // Promise.withResolvers needs ES2024 and this project targets ES2021, so the
  // resolver is captured via the executor form.
  const askKeyPassphrase = (
    keyRow: string,
    keyName: string,
    passphraseName: string,
  ): Promise<{ saved: boolean; row?: string }> =>
    new Promise((resolve) => setPassphraseAsk({ keyRow, keyName, passphraseName, resolve }))
  // ── Effective/provenance state ─────────────────────────────────────────
  const [effectiveData, setEffectiveData] = createSignal<Record<string, EffectiveProfileDTO>>({})
  const [dirtyFields, setDirtyFields] = createSignal<Set<string>>(new Set())
  const [profileMoveImpact, setProfileMoveImpact] = createSignal<GroupImpactResponse | null>(null)
  // ── Connection test state per profile ────────────────────────────────
  const [probeBusy, setProbeBusy] = createSignal<Set<string>>(new Set())

  // ── Host key accept state (nocx-ved0) ────────────────────────────────
  // A probe that fails on the host key IS the question — first contact or a
  // changed key — so it is raised as a decision dialog rather than a toast.
  // changed=false is the routine accept (unknown host); changed=true is the
  // MITM-signature case and must never be the default action.
  const [pendingHostKey, setPendingHostKey] = createSignal<{
    profile: SSHProfile
    evidence: HostKeyEvidence
  } | null>(null)
  const [hostKeyBusy, setHostKeyBusy] = createSignal(false)
  const [sessionStatuses, setSessionStatuses] = createSignal<Record<string, SessionStatus>>({})

  // ── Filter ─────────────────────────────────────────────────────────────
  const [searchQuery, setSearchQuery] = createSignal('')

  // ── Group collapse (expand/collapse members per group) ─────────────
  const [collapsedGroups, setCollapsedGroups] = createSignal<Set<string>>(new Set())
  // ── Quick-connect dialog (creation starts from one field) ─────────────
  const [quickConnectOpen, setQuickConnectOpen] = createSignal(false)
  const [quickConnectValue, setQuickConnectValue] = createSignal('')
  // The live ~/.ssh/config aliases, for the editor's "this would shadow an
  // alias" hint. Read once per mount, silently: the hint is information, and
  // a machine whose config cannot be read simply has no hint (ALX-3576 §4).
  const [sshAliases, setSshAliases] = createSignal<SSHAliasEntry[]>([])
  let sshAliasesAsked = false
  function ensureSshAliases(): void {
    if (sshAliasesAsked) return
    sshAliasesAsked = true
    void Promise.resolve(props.client.listSSHAliases())
      .then((resp) => setSshAliases(resp?.aliases ?? []))
      .catch(() => setSshAliases([]))
  }
  const [importSource, setImportSource] = createSignal<ImportSource>('sshConfig')
  const [importOpen, setImportOpen] = createSignal(false)
  const [importFile, setImportFile] = createSignal<File | null>(null)
  const [importBusy, setImportBusy] = createSignal(false)
  const [importPassphrase, setImportPassphrase] = createSignal('')
  const [previewResult, setPreviewResult] = createSignal<TabbyPreviewResponse | null>(null)
  const [previewOpen, setPreviewOpen] = createSignal(false)
  const [executeBusy, setExecuteBusy] = createSignal(false)
  // A dismissed read must not reopen a dialog or settle a newer request.
  let importGeneration = 0
  let disposed = false
  onCleanup(() => {
    disposed = true
    importGeneration++
  })
  // Where the SSH config actually is, per the backend. Null until asked.
  const [sshConfigPath, setSSHConfigPath] = createSignal<SSHConfigPathResult | null>(null)
  // ── Group editor dialog ──────────────────────────────────────────────
  const [editingGroup, setEditingGroup] = createSignal<ProfileGroup | null>(null)
  const [groupDialogOpen, setGroupDialogOpen] = createSignal(false)
  const [groupDraft, setGroupDraft] = createSignal<ProfileGroup | null>(null)
  const [groupImpact, setGroupImpact] = createSignal<GroupImpactResponse | null>(null)
  const [groupImpactBusy, setGroupImpactBusy] = createSignal(false)
  const [groupApplyBusy, setGroupApplyBusy] = createSignal(false)
  const [deleteGroupId, setDeleteGroupId] = createSignal<string | null>(null)

  /** The name behind deleteGroupId, for the confirmation to say out loud. */
  const deleteGroupName = createMemo(() => {
    const id = deleteGroupId()
    if (!id) return ''
    return groups().find((g) => g.id === id)?.name ?? ''
  })
  const [deleteImpact, setDeleteImpact] = createSignal<GroupImpactResponse | null>(null)
  const [deleteConfirmOpen, setDeleteConfirmOpen] = createSignal(false)
  const [deleteBusy, setDeleteBusy] = createSignal(false)
  const [dangerConfirmed, setDangerConfirmed] = createSignal(false)
  const [groupSection, setGroupSection] = createSignal('general')
  const [profileSection, setProfileSection] = createSignal('general')
  // ── Four-way key input state (publicKey auth) ────────────────────────
  // The mode vocabulary and the suppliesMaterial predicate live in
  // KeyMaterialInput — the same component the Secrets page uses. The state
  // itself stays here: the save paths and the bound-row secret own it.

  // Profile editor key state
  const [profileKeyMode, setProfileKeyMode] = createSignal<KeyInputMode>(DEFAULT_KEY_MODE)
  const [profileKeyText, setProfileKeyText] = createSignal('')
  const [profileKeyFingerprint, setProfileKeyFingerprint] = createSignal<string | undefined>(
    undefined,
  )
  const [profileKeyTextError, setProfileKeyTextError] = createSignal<string | undefined>(undefined)

  // Group editor key state
  const [groupKeyMode, setGroupKeyMode] = createSignal<KeyInputMode>(DEFAULT_KEY_MODE)
  const [groupKeyText, setGroupKeyText] = createSignal('')
  const [groupKeyFingerprint, setGroupKeyFingerprint] = createSignal<string | undefined>(undefined)
  const [groupKeyTextError, setGroupKeyTextError] = createSignal<string | undefined>(undefined)

  /** The impact, but only when it names a consequence. Null otherwise. */
  const groupImpactWorthShowing = createMemo(() => {
    const i = groupImpact()
    if (!i) return null
    if ((i.affectedProfiles?.length ?? 0) === 0 && !i.dangerous) return null
    return i
  })

  /**
   * The rail's sections. Fixed, and deliberately without a blast-radius entry:
   * the preview exists so that the consequence is seen BEFORE applying, and a
   * section is something the user can decline to open. It is pinned under the
   * pane instead, visible from whichever section made the change.
   */
  /**
   * The name is required, and the message belongs under the field: it is field
   * validation, answered by editing the field, and it clears as you type.
   */
  const groupValidation = createFormValidation(
    {
      // Not kit `required('Name')`: that validator hardcodes the English word
      // order ("X is required"), which cannot be reassembled for Russian. The
      // whole sentence is one catalogue key instead; en stays byte-identical.
      name: () => {
        const value = groupDraft()?.name ?? ''
        return value.trim() === ''
          ? t('connections.group.nameRequired', 'Name is required')
          : undefined
      },
    },
    { controlId: (field) => (field === 'name' ? 'group-name' : field) },
  )

  // The one kit-owned answer to "how a form refuses a submit". The group
  // editor is a Tabs surface too: the offending field may be on a section the
  // user is not looking at, so the reveal hook opens the General section
  // before the gate tries to focus it — without this the dialog would report
  const groupGate = createSubmitGate(groupValidation, {
    reveal: () => {
      setGroupSection('general')
    },
  })

  // ── Data loading ────────────────────────────────────────────────────────
  async function loadAll() {
    try {
      const [p, g] = await Promise.all([props.client.listProfiles(), props.client.listGroups()])
      setProfiles(p ?? [])
      setGroups(g ?? [])
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to load connections', { message })
      showToast({
        level: 'danger',
        message: `${t('connections.load.failedHead', 'Could not load connections:')} ${message}${t('connections.load.failedTail', '. The list may be out of date')}`,
      })
    }
  }

  /** Load the vault inventory for the secret pickers. Called when an editor
   *  opens — the vault is accessed for data at that moment, not when the
   *  connections LIST is shown (the list does not need the vault). If the
   *  vault is sealed, the dispatcher's vault seam raises the unlock prompt
   *  and retries on success; cancelling leaves the rows empty. */
  async function loadSecretRows(): Promise<void> {
    // Clear first: a re-opened editor must not briefly offer rows from a
    // previous load while this request is pending (possibly an unlock dialog).
    setSecretRows([])
    let rows: InventoryEntry[] = []
    try {
      const inv = await props.vaultClient?.inventory()
      rows = inv?.entries ?? []
    } catch {
      rows = []
    }
    setSecretRows(rows)
  }

  /** Every password secret the auth editor can NAME. The inventory is the
   *  first word, but a row minted in THIS editor session is not in it until
   *  the post-mint reload lands — the binding made a moment ago must not read
   *  as an unknown secret in the meantime (W3). The minted name is
   *  authoritative: the backend stores the requested name unchanged
   *  (ADR-0016). */
  const passwordEntries = createMemo((): SecretEntry[] => {
    const rows = vaultOffersSecrets() ? secretRows().filter((e) => e.kind === 'password') : []
    const entries: SecretEntry[] = rows.map((e) => ({ id: e.id, name: e.name }))
    for (const [id, name] of mintedPasswordNames()) {
      if (!entries.some((e) => e.id === id)) entries.push({ id, name })
    }
    return entries
  })
  const vaultState = (): VaultState => props.vaultController?.status()?.state ?? 'unknown'

  /**
   * Mint a connection password and bind it, at the action moment (ADR-0017,
   * W8): the secret is stored AND the binding is written to the stored
   * profile when the person commits it — not when the profile is saved. So
   * there is no window in which a secret exists bound to nothing, and a later
   * Cancel of the editor will not undo the write.
   *
   * ONE mint, TWO doors (nocx-3o0ed.4). The field's lock offers to store what
   * the person typed; its "Add a secret…" row opens the generator. Both land
   * here, because two implementations of "store this password and bind it"
   * would agree everywhere anyone looked and disagree on the partial-failure
   * paths below, which are the ones nobody looks at.
   *
   * Resolves with the row when it landed, and with `undefined` when the vault
   * refused or the person cancelled — the field then keeps what it was
   * holding rather than showing a reference to a secret that does not exist.
   */
  async function mintProfilePassword(
    owner: EditorOpening,
    password: string,
    persistOnMint = true,
  ): Promise<SecretEntry | undefined> {
    const draft = editing()
    if (!draft) return undefined
    const current = { ...draft, options: { ...draft.options } }
    const authChanged = dirtyFields().has('auth')
    const isNew = !current.id || !profiles().some((p) => p.id === current.id)
    const generatedName = secretNameFor(
      'password',
      loginLabel(current.options.user, current.options.host),
    )
    let minted: { row: string } | null = null
    const run = async (): Promise<void> => {
      minted = await props.client.savePassword(password, generatedName)
    }
    const bind = async (): Promise<void> => {
      if (!minted) return
      const mintedRow: { row: string } = minted
      whileOpen(owner, () => {
        setEditing((prev) =>
          prev ? { ...prev, options: { ...prev.options, passwordSecret: mintedRow.row } } : prev,
        )
        setDirtyFields((prev) => new Set(prev).add('passwordSecret'))
        setMintedPasswordNames((prev) => {
          const next = new Map(prev)
          next.set(mintedRow.row, generatedName)
          return next
        })
        setProfilePasswordValue('')
      })
      void loadSecretRows()
      if (!isNew && persistOnMint) {
        try {
          await props.client.patchProfile({
            id: current.id,
            set: {
              ...(authChanged ? { 'options.auth': current.options.auth ?? '' } : {}),
              'options.passwordSecret': mintedRow.row,
            },
          })
        } catch (err) {
          const message = (err as Error).message
          log.error('Failed to persist the password binding', { message })
          showToast({
            level: 'warning',
            message: t(
              'connections.password.bindingRecovery',
              'Password "{password}" was created in the vault but not bound to "{name}": {reason}. Open "{name}", choose "{password}" in the password field and press Save Connection.',
              { password: generatedName, name: current.name, reason: message },
            ),
          })
        }
      }
    }
    const fail = (err: unknown): void => {
      if (err instanceof VaultOperationCancelledError) {
        // A cancelled vault prompt leaves the password unsaved with nothing
        // on screen to say why. Silence here reads as success (AGENTS.md: a
        // soft degrade must be visible in the product).
        log.warn('Password save cancelled: the vault prompt was closed', {})
        showToast({
          level: 'warning',
          message: t(
            'connections.password.cancelled',
            'Password was not saved — the vault prompt was cancelled.',
          ),
        })
        return
      }
      const message = (err as Error).message
      log.error('Failed to save password', { message })
      showToast({
        level: 'danger',
        message: `${t('connections.password.saveFailedHead', 'Could not save the password:')} "${current.name}": ${message}`,
      })
    }
    const mint = (async (): Promise<SecretEntry | undefined> => {
      try {
        if (props.vaultController) {
          await props.vaultController.saveSecretWithVault(run, 'save this password')
        } else {
          await run()
        }
        await bind()
      } catch (err) {
        fail(err)
        return undefined
      }
      return minted === null
        ? undefined
        : { id: (minted as { row: string }).row, name: generatedName }
    })()
    // A Save pressed while the mint is still resolving must wait for the
    // bind: the save must write a profile that carries the binding (W8 — the
    // save that landed before the bind produced the auth-without-secret
    // profile on disk).
    owner.pendingMints.add(mint)
    void mint.finally(() => owner.pendingMints.delete(mint))
    return mint
  }

  /** The generator door: the panel's "Add a secret…" row raises PasswordEditor
   *  and resolves with the row it minted, so the field replaces the word the
   *  person typed with the reference — exactly as taking an existing row
   *  does. */
  function openPasswordAsk(owner: EditorOpening): Promise<SecretEntry | undefined> {
    let answer = Promise.resolve<SecretEntry | undefined>(undefined)
    whileOpen(owner, () => {
      if (owner.settlePasswordAsk !== undefined) return
      setProfilePasswordValue('')
      setProfilePasswordOpen(true)
      answer = new Promise((resolve) => {
        owner.settlePasswordAsk = resolve
      })
    })
    return answer
  }
  function closePasswordAsk(owner: EditorOpening, entry?: SecretEntry): void {
    whileOpen(owner, () => {
      setProfilePasswordOpen(false)
      const settle = owner.settlePasswordAsk
      owner.settlePasswordAsk = undefined
      settle?.(entry)
    })
  }

  /** The composition root's panel, listing the rows a PASSWORD field may bind
   *  to. The filter is the one the pickers always had — a connection password
   *  is a password-kind secret (ADR-0017) — and it is applied here, once, by
   *  answering `list` from this surface's own inventory read rather than from
   *  a second one (AD-8). A row minted a moment ago is in it before the
   *  inventory catches up, for the reason W3 gives. */
  const passwordListSource = (): SecretPickerSource | undefined => {
    const base = props.secretSource
    if (base === undefined) return undefined
    return {
      ...base,
      list: async () => {
        await loadSecretRows()
        return passwordEntries()
      },
    }
  }

  /** The profile editor's password field: the list above, with the two CREATE
   *  doors answered where the binding lives. A store row carries the text the
   *  person typed, so it mints that; the plain "Add a secret…" row carries
   *  none, so it raises the generator. */
  const profilePasswordSource = (): SecretPickerSource | undefined => {
    const base = passwordListSource()
    if (base === undefined) return undefined
    return {
      ...base,
      requestCreate: (_name, value) => {
        const owner = opening
        if (!owner) return Promise.resolve(undefined)
        return value === undefined || value === ''
          ? openPasswordAsk(owner)
          : mintProfilePassword(owner, value)
      },
    }
  }

  // ── Import ────────────────────────────────────────────────────────────

  const IMPORT_SOURCES = createMemo((): { value: ImportSource; label: string }[] => {
    const cfg = sshConfigPath()
    return [
      // The path is the backend's answer, not a guess. Until it arrives the
      // option is named without one rather than with a plausible fiction.
      {
        value: 'sshConfig',
        label: cfg?.path
          ? t('connections.import.sshConfigPath', 'SSH config ({path})', { path: cfg.path })
          : t('connections.import.sshConfig', 'SSH config'),
      },
      { value: 'tabby', label: t('connections.import.tabbyConfig', 'Tabby config (.yml/.yaml)') },
    ]
  })

  // Integration-method options, tracked so a locale switch re-renders the
  // label. The editor's field is the only Select that offers them: a group
  // cannot hold a default for something that is not a connection's (frame 6).
  const hostModeOptions = createMemo(() =>
    HOST_MODES.map((m) => ({ value: m.value, label: t(m.labelKey, m.labelFallback) })),
  )

  const importHint = createMemo(() => {
    switch (importSource()) {
      case 'sshConfig': {
        const cfg = sshConfigPath()
        if (cfg && !cfg.available) {
          return t(
            'connections.import.noSshReaderHint',
            'This build has no SSH config reader wired, so there is nothing to import from.',
          )
        }
        const where = cfg?.path
          ? `${t('connections.import.thisMachine', 'this machine’s')} ${cfg.path}`
          : t('connections.import.thisMachineSsh', 'this machine’s SSH config')
        return `${t('connections.import.sshHintReads', 'Reads')} ${where} ${t('connections.import.sshHintTail', 'and saves its aliases as connections. An alias whose name or host is already saved is skipped, so running it twice is safe.')}`
      }
      case 'tabby':
        return t(
          'connections.import.tabbyHint',
          'Connections, groups and secrets from a Tabby configuration. A preview is shown before anything is written so you can review collisions and skipped secrets.',
        )
    }
  })

  function openImportDialog() {
    if (importBusy() || executeBusy() || previewOpen()) return
    setImportSource('sshConfig')
    setImportFile(null)
    setImportPassphrase('')
    setImportOpen(true)
    // Asked on open rather than on mount: it is only ever needed to draw this
    // dialog, and most sessions never open it.
    if (sshConfigPath() === null) {
      props.client
        .sshConfigPath()
        .then(setSSHConfigPath)
        .catch((err: unknown) => {
          // Not worth a toast — the label falls back to naming no path, and
          // the import itself reports its own failure if it comes to that.
          log.warn('Could not resolve the SSH config path', { message: (err as Error).message })
        })
    }
  }

  function closeImportDialog() {
    if (importBusy() && importSource() !== 'tabby') return
    importGeneration++
    setImportBusy(false)
    setImportOpen(false)
    setImportFile(null)
    setImportPassphrase('')
  }

  async function runImport() {
    if (!importOpen() || importBusy() || executeBusy()) return
    const source = importSource()
    const file = importFile()
    const passphrase = importPassphrase() || undefined
    if (source !== 'sshConfig' && !file) {
      showToast({
        level: 'warning',
        message: t('connections.import.chooseFile', 'Choose a file to import'),
      })
      return
    }

    const generation = ++importGeneration
    setImportBusy(true)
    try {
      switch (source) {
        case 'sshConfig': {
          const { profilesImported, skipped } = await props.client.importSSHConfig()
          if (profilesImported === 0 && skipped === 0) {
            showToast({
              level: 'info',
              message: t('connections.import.nothingToImport', 'No SSH config aliases to import'),
            })
          } else if (skipped > 0) {
            // Sticky: "12 imported" alone reads as everything, and the
            // skipped ones are the part the user may want to go look at.
            showToast({
              level: 'warning',
              duration: 0,
              message:
                `${t('connections.import.importedFromSsh', 'Imported connections from ~/.ssh/config:')} ${profilesImported}, ` +
                `${t('connections.import.skippedHead', 'skipped (name or host already saved):')} ${skipped}`,
            })
          } else {
            showToast({
              level: 'success',
              message: `${t('connections.import.importedFromSsh', 'Imported connections from ~/.ssh/config:')} ${profilesImported}`,
            })
          }
          break
        }
        case 'tabby': {
          // Preview first, then open preview dialog for confirmation.
          const config = await file!.text()
          if (generation !== importGeneration) return
          const preview = await props.client.tabbyPreview(config, passphrase)
          if (generation !== importGeneration) return
          setPreviewResult(preview)
          closeImportDialog()
          setPreviewOpen(true)
          return
        }
      }
      if (generation !== importGeneration) return
      setImportBusy(false)
      closeImportDialog()
      await loadAll()
    } catch (err) {
      if (generation !== importGeneration) return
      const message = (err as Error).message
      log.error('Import failed', { source, message })
      showToast({
        level: 'danger',
        message: `${t('connections.import.failedHead', 'Import failed:')} ${message}`,
      })
    } finally {
      if (generation === importGeneration) setImportBusy(false)
    }
  }

  function closePreview() {
    if (executeBusy()) return
    setPreviewOpen(false)
    setPreviewResult(null)
  }

  async function executeImport() {
    const preview = previewResult()
    if (!preview || !previewOpen() || executeBusy()) return
    setExecuteBusy(true)

    const doExecute = async (): Promise<void> => {
      if (disposed || previewResult() !== preview) return
      const result = await props.client.tabbyExecute(preview.planToken)
      if (disposed || previewResult() !== preview) return
      setPreviewOpen(false)
      setPreviewResult(null)
      showToast({
        level: 'success',
        message: `${t('connections.import.importedProfilesHead', 'Imported connections:')} ${result.profilesImported}, ${t('connections.import.importedGroupsHead', 'groups:')} ${result.groupsImported}`,
      })
      await loadAll()
    }

    try {
      if (preview.secretsToImport > 0 && props.vaultController) {
        await props.vaultController.saveSecretWithVault(doExecute, 'import connections')
      } else {
        await doExecute()
      }
    } catch (err) {
      // Cancelling setup/unlock did not commit the plan. Keep it for retry.
      if (disposed || previewResult() !== preview || err instanceof VaultOperationCancelledError)
        return
      const reason =
        err instanceof RpcError && err.data && typeof err.data === 'object' && 'reason' in err.data
          ? err.data.reason
          : undefined
      if (reason === 'tabby-preview-stale' || reason === 'tabby-publication-uncertain') {
        setPreviewOpen(false)
        setPreviewResult(null)
        showToast({
          level: 'warning',
          message:
            reason === 'tabby-preview-stale'
              ? t(
                  'connections.preview.stale',
                  'Connections or the Vault destination changed. Preview the import again.',
                )
              : t(
                  'connections.preview.publicationUncertain',
                  'The import may have been saved. Check Connections and Vault before trying again.',
                ),
        })
        await loadAll()
        return
      }
      const message = (err as Error).message
      log.error('Tabby import failed', { message })
      showToast({
        level: 'danger',
        message: `${t('connections.import.tabbyFailedHead', 'Tabby import failed:')} ${message}`,
      })
    } finally {
      if (!disposed) setExecuteBusy(false)
    }
  }
  function openGroupEditor(group: ProfileGroup) {
    setEditingGroup(group)
    setGroupDraft(JSON.parse(JSON.stringify(group)) as ProfileGroup)
    setGroupImpact(null)
    setDangerConfirmed(false)
    setGroupSection('general')
    groupValidation.reset()
    const gd = group.defaults ?? {}
    setGroupKeyMode(gd.keySecret ? 'secret' : gd.keyPath ? 'path' : DEFAULT_KEY_MODE)
    setGroupKeyText('')
    setGroupKeyFingerprint(undefined)
    setGroupKeyTextError(undefined)
    void loadSecretRows()
    setGroupDialogOpen(true)
  }

  /**
   * Open the group editor on a blank group.
   *
   * The id stays empty: the backend mints it on groups.create, the same way it
   * mints a profile id. A renderer that invented one would have to know the
   * store's uniqueness rule, and it is not the renderer's rule.
   */
  function startNewGroup() {
    openGroupEditor({ id: '', name: '' })
  }

  function closeGroupEditor() {
    setGroupPasswordDraft('')
    setGroupDialogOpen(false)
    setEditingGroup(null)
    setGroupDraft(null)
    setGroupImpact(null)
    setGroupImpactBusy(false)
    setDangerConfirmed(false)
    setGroupKeyMode(DEFAULT_KEY_MODE)
    setGroupKeyText('')
    setGroupKeyFingerprint(undefined)
    setGroupKeyTextError(undefined)
  }

  async function computeGroupImpact(draft: ProfileGroup) {
    if (!draft.id) return
    setDangerConfirmed(false)
    setGroupImpactBusy(true)
    try {
      const result = await props.client.groupImpact({ group: draft })
      if (groupDraft() === draft) setGroupImpact(result)
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to compute group impact', { message })
      if (groupDraft() === draft) setGroupImpact(null)
    } finally {
      if (groupDraft() === draft) setGroupImpactBusy(false)
    }
  }

  async function saveGroup() {
    const draft = groupDraft()
    if (!draft) return
    // The gate refuses: every failing field is revealed, the first is focused
    // (the reveal hook opened the section holding it first), and the count is
    // announced through the toast region.
    if (!(await groupGate())) return
    setGroupApplyBusy(true)
    try {
      const defaults = draft.defaults ?? {}
      const password = groupPasswordDraft()
      if (
        draft.id &&
        !(defaults.auth === 'password' && password) &&
        defaults.passwordSecret &&
        defaults.passwordSecret !== editingGroup()?.defaults?.passwordSecret
      ) {
        if (!groupImpact() || groupImpactBusy()) await computeGroupImpact(draft)
        if (groupDraft() !== draft) return
        if (!groupImpact())
          throw new Error(
            t(
              'connections.group.impactUnavailable',
              'Could not check affected connections. Try again.',
            ),
          )
        if (groupImpact()?.dangerous && !dangerConfirmed()) return
      }
      if (defaults.auth === 'password' && password) {
        let row: string | undefined
        const store = async () => {
          row = (await props.client.savePassword(password, secretNameFor('password', draft.name)))
            .row
        }
        if (props.vaultController)
          await props.vaultController.saveSecretWithVault(store, 'save this password')
        else await store()
        if (!row || groupDraft() !== draft || groupPasswordDraft() !== password) return
        setGroupPasswordDraft('')
        const bound = { ...draft, defaults: { ...defaults, passwordSecret: row } }
        setGroupDraft(bound)
        void loadSecretRows()
        // Recheck affected connections with the new binding before applying.
        setGroupImpact(null)
        return await saveGroup()
      }
      // Key material save (publicKey paste mode in group defaults)
      if (defaults.auth === 'publicKey' && suppliesMaterial(groupKeyMode()) && groupKeyText()) {
        const generatedName = secretNameFor('private-key', draft.name)
        const saveKeymat = () => props.client.saveKeyMaterial(groupKeyText(), generatedName)
        let result: { row: string; fingerprint: string; passphraseWanted: boolean } | null = null
        const run = async () => {
          result = await saveKeymat()
        }
        try {
          if (props.vaultController) {
            await props.vaultController.saveSecretWithVault(run, 'save this key')
          } else {
            await run()
          }
        } catch (err) {
          if (err instanceof VaultOperationCancelledError) return
          const message = (err as Error).message
          log.error('Failed to save key material for group defaults', { message })
          showToast({
            level: 'danger',
            message: `${t('connections.toasts.saveKeyFailedHead', 'Could not save the key:')} ${message}`,
          })
          return
        }
        const saved = result!
        setGroupDefaultsField('keySecret', saved.row)
        setGroupDefaultsField('keyPath', undefined)
        if (saved.passphraseWanted) {
          const outcome = await askKeyPassphrase(
            saved.row,
            // The prompt names the LOGIN the key belongs to — not the key's
            // own generated name ("Key for …"), which would title the prompt
            // "Passphrase for Key for deploy@host".
            draft.name,
            secretNameFor('key-passphrase', draft.name),
          )
          if (outcome.saved && outcome.row) {
            setGroupDefaultsField('keyPassphraseSecret', outcome.row)
          }
        }
        setGroupKeyText('')
        // Recurse to save the updated draft: the recursion re-reads
        // groupDraft(), which the setGroupDefaultsField calls above updated.
        return saveGroup()
      }
      // A group whose defaults name vault secrets IS a vault access: while
      // the vault is sealed the user must be asked to unlock, never silently
      // allowed to bind rows the vault cannot currently back.
      const gd = draft.defaults ?? {}
      const hasBindings = !!(gd.passwordSecret || gd.keySecret || gd.keyPassphraseSecret)
      const persist = async (): Promise<void> => {
        if (!draft.id) {
          await props.client.createGroup(draft)
        } else {
          await props.client.groupApply([draft])
        }
      }
      if (hasBindings && props.vaultController) {
        await props.vaultController.saveSecretWithVault(persist, 'use a saved secret')
      } else {
        await persist()
      }
      closeGroupEditor()
      await loadAll()
      showToast({
        level: 'success',
        message: `${t('connections.toasts.savedGroup', 'Saved group')} "${draft.name}"`,
      })
    } catch (err) {
      if (err instanceof VaultOperationCancelledError) return
      if (
        err instanceof RpcError &&
        typeof err.data === 'object' &&
        err.data &&
        'reason' in err.data &&
        err.data.reason === 'invalid-key'
      ) {
        const detail = (err as Error).message
        setGroupKeyTextError(detail)
        showToast({
          level: 'danger',
          message: `${t('connections.toasts.saveKeyFailedHead', 'Could not save the key:')} ${detail}`,
        })
        log.error('Invalid key material in group defaults', { message: detail })
        setGroupApplyBusy(false)
        return
      }
      const message = (err as Error).message
      log.error('Failed to save group', { message })
      showToast({
        level: 'danger',
        message: `${t('connections.toasts.saveGroupFailedHead', 'Could not save group:')} ${message}`,
      })
    } finally {
      setGroupApplyBusy(false)
    }
  }

  function confirmDeleteGroup(group: ProfileGroup) {
    setDeleteGroupId(group.id)
    void computeDeleteImpact(group.id)
    setDeleteConfirmOpen(true)
  }

  async function computeDeleteImpact(groupId: string) {
    setDeleteBusy(true)
    try {
      const result = await props.client.groupImpact({ deleteGroupId: groupId })
      setDeleteImpact(result)
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to compute delete impact', { message })
      setDeleteImpact(null)
      showToast({
        level: 'danger',
        message: `${t('connections.toasts.previewDeleteFailedHead', 'Could not preview deletion:')} ${message}`,
      })
    } finally {
      setDeleteBusy(false)
    }
  }

  async function executeDeleteGroup() {
    const gid = deleteGroupId()
    if (!gid) return
    setDeleteBusy(true)
    try {
      await props.client.deleteGroup(gid)
      setDeleteConfirmOpen(false)
      setDeleteGroupId(null)
      setDeleteImpact(null)
      await loadAll()
      showToast({
        level: 'success',
        message: t('connections.toasts.groupDeleted', 'Group deleted'),
      })
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to delete group', { message })
      showToast({
        level: 'danger',
        message: `${t('connections.toasts.deleteGroupFailedHead', 'Could not delete group:')} ${message}`,
      })
    } finally {
      setDeleteBusy(false)
    }
  }

  function cancelDeleteGroup() {
    setDeleteConfirmOpen(false)
    setDeleteGroupId(null)
    setDeleteImpact(null)
  }

  function setGroupField(key: keyof ProfileGroup, value: unknown) {
    const current = groupDraft()
    if (!current) return
    const updated = { ...current, [key]: value }
    setGroupDraft(updated)
    void computeGroupImpact(updated)
  }

  function setGroupDefaultsField(key: string, value: unknown) {
    const current = groupDraft()
    if (!current) return
    // Convert types based on field — the backend expects typed sparse values.
    let typed: unknown = value
    if (value === '' || value === undefined || value === null) {
      typed = undefined // unset — let the empty delete below handle it
    } else {
      const numericFields = new Set(['port', 'keepaliveInterval', 'readyTimeout'])
      if (numericFields.has(key)) {
        const n = Number(value)
        typed = isNaN(n) ? undefined : n
      } else if (key === 'agentForward') {
        typed = value === true || value === 'true'
      }
    }
    const defaults = { ...(current.defaults || {}), [key]: typed }
    if (typed === undefined || typed === null) {
      delete defaults[key]
    }
    const updated = { ...current, defaults } as ProfileGroup
    setGroupDraft(updated)
    void computeGroupImpact(updated)
  }

  /**
   * The group's defaults, split the way the connection editor splits the same
   * settings. Nine fields in one list is what made this dialog a tube; they
   * were never one subject anyway — a secret binding and a keepalive
   * interval are not read at the same moment.
   */
  const connectionDefaults = (): { key: string; label: string }[] => [
    { key: 'port', label: t('connections.group.fieldPort', 'Port') },
    { key: 'jumpHost', label: t('connections.group.fieldJumpServer', 'Jump server') },
  ]

  const advancedDefaults = (): { key: string; label: string }[] => [
    {
      key: 'keepaliveInterval',
      label: t('connections.group.fieldKeepaliveInterval', 'Keepalive interval (ms)'),
    },
    { key: 'readyTimeout', label: t('connections.group.fieldReadyTimeout', 'Ready timeout (ms)') },
    { key: 'agentForward', label: t('connections.group.fieldAgentForward', 'Agent forward') },
    { key: 'portDiscovery', label: t('connections.group.fieldPortDiscovery', 'Port discovery') },
  ]

  /** Human-readable field labels for the impact summary. */
  function fieldLabel(key: string): string {
    const m: Record<string, string> = {
      port: t('connections.impact.fieldPort', 'port'),
      user: t('connections.impact.fieldUsername', 'username'),
      auth: t('connections.impact.fieldAuth', 'auth mode'),
      jumpHost: t('connections.impact.fieldJumpServer', 'jump server'),
      keepaliveInterval: t('connections.impact.fieldKeepaliveInterval', 'keepalive interval'),
      readyTimeout: t('connections.impact.fieldReadyTimeout', 'ready timeout'),
      agentForward: t('connections.impact.fieldAgentForwarding', 'agent forwarding'),
      portDiscovery: t('connections.impact.fieldPortDiscovery', 'port discovery'),
    }
    return m[key] ?? key
  }

  function renderImpactSummary(impact: GroupImpactResponse): JSX.Element {
    const profiles = impact.affectedProfiles ?? []
    const dangerous = impact.dangerous
    if (profiles.length === 0)
      return <p class="cm-impact-none">{t('connections.impact.none', 'No connections affected')}</p>

    const dangerousCount = profiles.filter((p) => p.diffs.some((d) => d.dangerous)).length

    return (
      <div class="cm-impact">
        <p class="cm-impact-count" role="status">
          {t('connections.impact.affectsHead', 'Affects')} <strong>{profiles.length}</strong>{' '}
          {profiles.length === 1
            ? t('connections.impact.connectionOne', 'connection')
            : t('connections.impact.connectionMany', 'connections')}
          <Show when={dangerous}>
            <span class="cm-impact-dangerous">
              {' '}
              &middot;{' '}
              {t('connections.impact.includesAuthChanges', 'includes auth-affecting changes')}
            </span>
          </Show>
        </p>
        <Show when={dangerous}>
          <div class="cm-impact-danger-badge" role="alert">
            {t('connections.impact.authChangeHead', 'This change affects authentication for')}{' '}
            {dangerousCount}{' '}
            {dangerousCount === 1
              ? t('connections.impact.authChangeConnOne', 'connection')
              : t('connections.impact.authChangeConnMany', 'connections')}{' '}
            {t('connections.impact.authChangeTail', 'and requires explicit confirmation.')}
          </div>
        </Show>
        <table class="cm-impact-table" role="list">
          <For each={profiles}>
            {(pi) => (
              <tr class="cm-impact-row" role="listitem">
                <td class="cm-impact-profile">{pi.profileName}</td>
                <td class="cm-impact-diffs">
                  <For each={pi.diffs}>
                    {(d) => (
                      <span
                        class="cm-impact-diff"
                        classList={{ 'cm-impact-diff-dangerous': d.dangerous }}
                      >
                        <Show
                          when={d.dangerous}
                          fallback={
                            <Badge tone="warning">
                              {t('connections.impact.diffChanged', 'changed')}
                            </Badge>
                          }
                        >
                          <Badge tone="danger">
                            {t('connections.impact.diffDangerous', 'dangerous')}
                          </Badge>
                        </Show>
                        {fieldLabel(d.field)}:{' '}
                        {typeof d.oldValue === 'string'
                          ? d.oldValue
                          : (JSON.stringify(d.oldValue) ?? '(none)')}{' '}
                        →{' '}
                        {typeof d.newValue === 'string'
                          ? d.newValue
                          : (JSON.stringify(d.newValue) ?? '(none)')}
                      </span>
                    )}
                  </For>
                </td>
              </tr>
            )}
          </For>
        </table>
      </div>
    )
  }
  function renderGroupEditor(): JSX.Element {
    // Read inside the accessors, never once at the top. A read up here makes
    // the whole editor one computation, so every keystroke rebuilt the form's
    // DOM and took the caret with it — the field lost focus after the first
    // character typed. Read per value and Solid updates the one attribute.
    function gv(key: string): unknown {
      const draft = groupDraft()
      if (!draft) return undefined
      if (key === 'name') return draft.name
      if (key === 'description') return draft.description ?? ''
      return (draft.defaults ?? {})[key]
    }

    function setG(key: string, v: string) {
      if (key === 'name' || key === 'description') {
        setGroupField(key, v)
      } else {
        setGroupDefaultsField(key, v)
      }
    }
    const jumpOptions = createMemo((): SelectOption[] =>
      jumpServerProfiles().map((p) => ({
        value: p.id,
        label: p.name,
      })),
    )

    // Not a component — a render helper for one row, so the fields are read
    // once at call time on purpose. Named parameters would trip the
    // no-destructure rule, which cannot tell the two apart.
    function renderDefault(field: { key: string; label: string }): JSX.Element {
      const key = field.key
      const label = field.label
      if (key === 'jumpHost') {
        return (
          <Field for={`group-default-${key}`} label={label}>
            <div class="cm-field-row">
              <Select
                value={gv(key) as string}
                onChange={(v) => setG(key, v || '')}
                options={jumpOptions()}
                placeholder={t('connections.group.notSetInherit', '— Not set (inherit) —')}
              />
            </div>
          </Field>
        )
      }
      if (key === 'agentForward') {
        return (
          <Checkbox
            label={label}
            checked={gv(key) === true}
            onChange={(v) => setG(key, v ? 'true' : '')}
          />
        )
      }
      if (key === 'portDiscovery') {
        return (
          <Field for={`group-default-${key}`} label={label}>
            <div class="cm-field-row">
              <Select
                value={(gv(key) as string) ?? ''}
                onChange={(v) => setG(key, v || '')}
                options={PORT_DISCOVERY_MODES.map((m) => ({ value: m, label: m }))}
                placeholder={t('connections.group.notSetInherit', '— Not set (inherit) —')}
              />
            </div>
          </Field>
        )
      }
      return (
        <TextField
          id={`group-default-${key}`}
          label={label}
          value={gv(key) != null ? String(gv(key)) : ''}
          type={
            key === 'port' ||
            key.includes('Timeout') ||
            key.includes('Count') ||
            key.includes('interval')
              ? 'number'
              : 'text'
          }
          onInput={(v) => setG(key, v)}
          placeholder={t('connections.group.notSetInherit', '— Not set (inherit) —')}
        />
      )
    }

    function renderDefaults(fields: { key: string; label: string }[]): JSX.Element {
      return (
        <Stack>
          <p class="cm-hint">
            {t(
              'connections.group.inheritedHint',
              'Inherited by every connection in this group and its subgroups, unless the connection overrides it.',
            )}
          </p>
          <For each={fields}>{(f) => renderDefault(f)}</For>
        </Stack>
      )
    }

    const groupKeyPathValue = () => (gv('keyPath') as string | undefined) ?? ''
    function handleGroupKeyPathChange(v: string | undefined) {
      setGroupDefaultsField('keyPath', v || undefined)
      // A path and a bound key secret are mutually exclusive (ADR-0017).
      setGroupDefaultsField('keySecret', undefined)
    }
    function renderConnectionDefaults(): JSX.Element {
      // An accessor, not a value: this function is called from a JSX position,
      // so a read here is a read by the computation that builds the whole tab.
      // `const auth = gv('auth')` made every keystroke in User rebuild the
      // section and drop the caret — the same defect the comment at the top of
      // this editor describes, reintroduced one line lower.
      const auth = () => gv('auth')
      return (
        <Stack>
          <p class="cm-hint">
            {t(
              'connections.group.inheritedHint',
              'Inherited by every connection in this group and its subgroups, unless the connection overrides it.',
            )}
          </p>
          <AuthenticationEditor
            id="group-default-auth"
            username={(gv('user') as string | undefined) || undefined}
            onUsernameChange={(value) => setGroupDefaultsField('user', value)}
            auth={auth() === undefined ? undefined : (auth() as AuthMode)}
            onAuthChange={(value) => setGroupDefaultsField('auth', value)}
            passwordEntries={passwordEntries()}
            vaultState={vaultState()}
            passwordSource={passwordListSource()}
            passwordDraft={groupPasswordDraft()}
            onPasswordDraftChange={setGroupPasswordDraft}
            passwordSecret={(gv('passwordSecret') as string | undefined) || undefined}
            onPasswordSecretChange={(value) => setGroupDefaultsField('passwordSecret', value)}
            publicKeyAction={
              <Field
                for="group-default-key"
                label={t('connections.group.privateKey', 'Private Key')}
              >
                <KeyMaterialInput
                  id="group-default-key"
                  mode={groupKeyMode()}
                  onModeChange={(value) => {
                    const prev = groupKeyMode()
                    if (value === 'material') {
                      handleGroupKeyPathChange(undefined)
                    } else if (prev === 'material') {
                      setGroupKeyText('')
                      setGroupKeyFingerprint(undefined)
                      setGroupKeyTextError(undefined)
                    }
                    if (value === 'secret') {
                      // Entering secret mode: the bound row replaces any
                      // typed/pasted material, and a path cannot stay set.
                      setGroupKeyText('')
                      setGroupKeyFingerprint(undefined)
                      setGroupKeyTextError(undefined)
                      setGroupDefaultsField('keyPath', undefined)
                    } else if (prev === 'secret') {
                      setGroupDefaultsField('keySecret', undefined)
                    }
                    if (value === 'path' || value === 'file') {
                      setGroupKeyText('')
                      setGroupKeyFingerprint(undefined)
                      setGroupKeyTextError(undefined)
                    }
                    setGroupKeyMode(value)
                  }}
                  secrets={
                    vaultOffersSecrets() ? secretRows().filter((e) => e.kind === 'private-key') : []
                  }
                  secretValue={(gv('keySecret') as string | undefined) || undefined}
                  onSecretChange={(v) => {
                    if (v) {
                      setGroupDefaultsField('keySecret', v)
                      setGroupDefaultsField('keyPath', undefined)
                      setGroupKeyText('')
                      setGroupKeyFingerprint(undefined)
                      setGroupKeyTextError(undefined)
                    } else {
                      setGroupDefaultsField('keySecret', undefined)
                    }
                  }}
                  pathValue={groupKeyPathValue()}
                  onPathChange={(v) => handleGroupKeyPathChange(v || undefined)}
                  pathPlaceholder={t('connections.group.notSetInherit', '— Not set (inherit) —')}
                  materialValue={groupKeyText()}
                  onMaterialChange={(v) => {
                    setGroupKeyText(v)
                    setGroupKeyTextError(undefined)
                  }}
                  error={groupKeyTextError()}
                  fingerprint={groupKeyFingerprint()}
                  openFileDialog={props.dialogClient?.openFileDialog.bind(props.dialogClient)}
                />
              </Field>
            }
          />
          <For each={connectionDefaults()}>{(field) => renderDefault(field)}</For>
        </Stack>
      )
    }

    return (
      <div class="cm-group-form">
        <Tabs
          items={[
            {
              id: 'general',
              label: t('connections.group.tabGeneral', 'General'),
              content: () => (
                <Stack>
                  <TextField
                    id="group-name"
                    label={t('connections.group.fieldName', 'Name')}
                    required
                    value={gv('name') as string}
                    error={groupValidation.error('name')}
                    onInput={(v) => {
                      setG('name', v)
                      groupValidation.answer('name', v)
                    }}
                    onBlur={() => groupValidation.touch('name')}
                  />
                  <TextField
                    id="group-description"
                    label={t('connections.group.fieldDescription', 'Description')}
                    value={gv('description') as string}
                    onInput={(v) => setG('description', v)}
                  />
                </Stack>
              ),
            },
            {
              id: 'connection',
              label: t('connections.group.tabConnection', 'Connection'),
              content: renderConnectionDefaults,
            },
            {
              id: 'advanced',
              label: t('connections.group.tabAdvanced', 'Advanced'),
              content: () => renderDefaults(advancedDefaults()),
            },
          ]}
          active={groupSection()}
          onChange={setGroupSection}
          ariaLabel={t('connections.group.sectionsAria', 'Group sections')}
        />

        {/* Pinned under the pane, not filed as a section. What a change is
            about to do to other connections has to be in front of the person
            making it, and a section is something you can decline to open. */}
        {/* Only when it has something to say. The block is a warning, and a
            warning that fires on every edit to report that nothing happened
            teaches the reader to stop looking at it — which is exactly the
            moment it needs to be read. */}
        <Show when={groupImpactWorthShowing()}>
          {(i) => (
            <div class="cm-group-impact">
              <Show
                when={!groupImpactBusy()}
                fallback={<p>{t('connections.impact.computing', 'Computing impact…')}</p>}
              >
                {renderImpactSummary(i())}
                <Show when={i().dangerous}>
                  <div class="cm-danger-confirm">
                    <Checkbox
                      label={t(
                        'connections.impact.confirmAuthChange',
                        'I understand this will change authentication for affected connections',
                      )}
                      checked={dangerConfirmed()}
                      onChange={(v) => {
                        setDangerConfirmed(v)
                      }}
                    />
                  </div>
                </Show>
              </Show>
            </div>
          )}
        </Show>
      </div>
    )
  }

  async function loadEffective(ids: string[]) {
    if (ids.length === 0) return
    try {
      const res = await props.client.loadEffective(ids)
      setEffectiveData((prev) => {
        const next = { ...prev }
        for (const eff of res.profiles) {
          next[eff.id] = eff
        }
        return next
      })
    } catch (err) {
      log.error('Failed to load effective data', { message: (err as Error).message })
    }
  }

  async function loadSessionStatuses() {
    const pids = profiles().map((x) => x.id)
    if (pids.length === 0) return
    try {
      const res = await props.client.sessionStatus(pids)
      setSessionStatuses(res.statuses ?? {})
    } catch (err) {
      log.error('Failed to load session status', { message: (err as Error).message })
    }
  }
  async function handleTest(profile: SSHProfile) {
    setProbeBusy((prev) => new Set(prev).add(profile.id))
    try {
      const res = await props.client.connectionTest(profile.id)
      if (
        res.outcome === 'needs-interactive' &&
        profile.options.keySecret &&
        !profile.options.keyPassphraseSecret
      ) {
        // An encrypted vault key with no stored passphrase: the key is fine,
        // it is only locked. Ask for the passphrase, bind it, and re-test —
        // not an error the user must decode.
        const outcome = await askKeyPassphrase(
          profile.options.keySecret,
          loginLabel(profile.options.user, profile.options.host),
          secretNameFor('key-passphrase', loginLabel(profile.options.user, profile.options.host)),
        )
        if (outcome.saved && outcome.row) {
          const bound = {
            ...profile,
            options: { ...profile.options, keyPassphraseSecret: outcome.row },
          }
          try {
            await props.client.updateProfile(bound)
            await loadAll()
          } catch (err) {
            const message = (err as Error).message
            log.error('Failed to save the key passphrase binding', { message })
            showToast({
              level: 'danger',
              message: `${t('connections.toasts.savePassphraseFailedHead', 'Could not save the passphrase:')} ${message}`,
            })
            return
          }
          return handleTest(bound)
        }
        return
      }
      if (
        (res.outcome === 'host-key-unknown' || res.outcome === 'host-key-changed') &&
        res.hostKey
      ) {
        // The outcome IS the question, and a toast cannot carry a decision:
        // raise the accept dialog. The two cases are separate controls — a
        // changed key never gets the routine accept button (nocx-6v1p).
        setPendingHostKey({
          profile,
          evidence: res.hostKey,
        })
        return
      }
      showToast({
        level: res.outcome === 'accepted' ? 'success' : 'warning',
        message: res.detail
          ? `${probeOutcomeLabel(res.outcome)}: ${res.detail}`
          : probeOutcomeLabel(res.outcome),
      })
    } catch (err) {
      const message = (err as Error).message
      // A WITHDRAWN TEST IS NOT A FAILED ONE (ADR-8eej3e66 §8). Pressing
      // Cancel withdraws the call, and the call's own rejection carries which
      // of the three answers it is — "It did not start — nothing was
      // changed.", "It finished." or "Checking what happened…" (a mutation's
      // row goes when it settles, so the sentence reaches the person here).
      // Reading "Test failed: The operation was aborted" for a cancel sent
      // people to fix a connection nothing had tested.
      if ((err as Error).name === 'AbortError') {
        log.info('Connection test withdrawn', { profileId: profile.id, message })
        showToast({ level: 'warning', message })
        return
      }
      log.error('Connection test failed', { profileId: profile.id, message })
      showToast({
        level: 'danger',
        message: `${t('connections.toasts.testFailedHead', 'Test failed:')} ${message}`,
      })
    } finally {
      setProbeBusy((prev) => {
        const next = new Set(prev)
        next.delete(profile.id)
        return next
      })
    }
  }

  /**
   * Accept the pending host key: append it to known_hosts via the client,
   * then re-probe — the accept only means something if the next test
   * succeeds. Declining (closing the dialog) writes nothing at all.
   */
  async function acceptPendingHostKey() {
    const pending = pendingHostKey()
    if (!pending) return
    setHostKeyBusy(true)
    try {
      await props.client.trustHostKey(pending.evidence.knownHostsHost, pending.evidence.key)
      setPendingHostKey(null)
      await handleTest(pending.profile)
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to trust host key', { host: pending.evidence.host, message })
      showToast({
        level: 'danger',
        message: `${t('connections.toasts.trustHostKeyFailedHead', 'Could not trust the host key:')} ${message}`,
      })
    } finally {
      setHostKeyBusy(false)
    }
  }

  // Initial load on mount — profiles, session status, and effective data.
  // loadAll triggers loadSessionStatuses and loadEffective internally after
  // profiles are set, so the async continuation does not need to be tracked.
  onMount(() => {
    void loadAll()
  })

  // After profiles load, fetch session status and effective data for them.
  createEffect(
    on(
      () =>
        profiles()
          .map((x) => x.id)
          .join(','),
      (ids) => {
        if (!ids) return
        void loadSessionStatuses()
        void loadEffective(ids.split(','))
      },
    ),
  )
  // The palette's "New connection" request.
  createEffect(
    on(
      () => props.newProfileRequest ?? 0,
      (n) => {
        if (n > 0) startNewProfile()
      },
    ),
  )
  // The far helper axis's "Host settings" request: a saved connection's
  // editor, on the field that decides whether its host may carry a helper.
  createEffect(
    on(
      () => props.editProfileRequest?.seq ?? 0,
      (seq) => {
        if (seq > 0) void openSavedProfile(props.editProfileRequest?.id ?? '')
      },
    ),
  )

  /** Load the list if the page mounted after the request, then open the
   *  saved connection on Advanced → Integration method. A connection the
   *  list does not hold is not opened: the pane asked about a record that
   *  was deleted underneath it, and inventing an empty editor would offer to
   *  write a host mode for nothing. */
  async function openSavedProfile(id: string): Promise<void> {
    if (id === '') return
    if (!profiles().some((p) => p.id === id)) await loadAll()
    const profile = profiles().find((p) => p.id === id)
    if (profile === undefined) return
    openEditDialog(profile)
    setProfileSection('advanced')
    // The field's panel is mounted on the next render; focus it there, the
    // same way saveHostMode reveals a failed write.
    queueMicrotask(() => document.getElementById('profile-integration-method')?.focus())
  }

  // ── Form / dialog helpers ─────────────────────────────────────────────

  function startNewProfile() {
    setQuickConnectValue('')
    setQuickConnectOpen(true)
  }

  function closeQuickConnect() {
    setQuickConnectOpen(false)
    setQuickConnectValue('')
  }

  function handleQuickConnect() {
    const q = quickConnectValue().trim()
    if (!q) {
      showToast({
        level: 'warning',
        message: t('connections.toasts.enterHost', 'Enter a host, alias, or connection string'),
      })
      return
    }

    const parsed = parseQuickConnect(q)
    // A host typed here is usually also the name somebody gave the connection
    // already. The draft arrives with a name nobody has, so the second
    // `macmini` is `macmini (2)` before a person ever sees the form — the
    // silent-clone defect arriving through its most-used door (ALX-3576 §4.3).
    const typedName = parsed.options.host || 'New connection'
    const profileName = uniqueProfileName(typedName, profiles())
    const renamed = profileName !== typedName
    const profile: SSHProfile = {
      id: '',
      type: 'ssh',
      name: profileName,
      options: {
        host: parsed.options.host,
        port: parsed.options.port ?? 22,
        user: parsed.options.user,
      },
    }

    // If the input had an ssh:// prefix, that's expected — nothing lost.
    // Report any other part that didn't survive: if the original contained
    // an '@' or ':' but parsing left the host empty, the format was wrong.
    const hadAtOrColon = q.includes('@') || q.includes(':')
    if (!parsed.options.host && hadAtOrColon) {
      showToast({
        level: 'warning',
        message: `${t('connections.toasts.parseFailedHead', 'Could not parse')} "${q}": ${t('connections.toasts.parseFailedTail', 'try "user@host:port" or "ssh://user@host:port"')}`,
      })
    }

    closeQuickConnect()
    openEditDialog(profile)
    // The name is where the reason to rename lives, so the form opens on it
    // when the host already occupied the one that was typed.
    if (renamed) queueMicrotask(() => document.getElementById('profile-name')?.focus())
  }

  function duplicateProfile(source: SSHProfile, confirmedCopies: readonly SSHProfile[] = []) {
    const base = source.name.replace(/ \(\d+\)$/, '') || source.name
    const name = uniqueProfileName(base, [...untrack(profiles), ...confirmedCopies, source], {
      alwaysSuffix: true,
    })
    const options = { ...source.options }
    delete options.helperConsent
    delete options.jumpPassword
    const owner = openEditDialog({ ...source, id: '', name, options }, confirmedCopies)
    queueMicrotask(() =>
      whileOpen(owner, () => document.querySelector<HTMLInputElement>('#profile-name')?.select()),
    )
  }

  function openEditDialog(profile: SSHProfile, confirmedCopies?: readonly SSHProfile[]) {
    const owner = beginOpening(confirmedCopies)
    setResolvedDraft(undefined)
    setClearedCredentialInputs(new Set<CredentialInput>())
    ensureSshAliases()
    setProfileSection('general')
    setEditing(profile)
    void loadHostMode(owner, profile)
    setDirtyFields(new Set<string>())
    profileValidation.reset()
    // Open on the key source the connection actually uses: the bound secret,
    // the path, or the default. A saved connection must show what it
    // authenticates with, not the first segment (b5bu).
    showCredentialKeyMode(profile)
    setProfileKeyText('')
    setProfileKeyFingerprint(undefined)
    setProfileKeyTextError(undefined)
    setDialogOpen(true)
    void loadSecretRows()
    return owner
  }

  /** The saved connection whose host record the field edits, when the draft
   *  still points at it. A draft has none: a method is keyed by the host's
   *  fingerprint, which only a saved connection's destination can be resolved
   *  to (ADR-727g63tr decision 1). */
  const savedHostProfile = createMemo<SSHProfile | undefined>(() => {
    const draft = editing()
    if (!draft?.id) return undefined
    return profiles().find((p) => p.id === draft.id)
  })

  /** Whether the draft's address differs from the one this connection has
   *  saved. The record is keyed by the saved destination, so the field cannot
   *  answer for an address nobody has resolved — the mockup's variant 2b.
   *  Port 22 and an absent port are the same address. */
  const hostAddressChanged = createMemo(() => {
    const draft = editing()
    const saved = savedHostProfile()
    if (!draft || !saved) return false
    return (
      (draft.options.host ?? '') !== (saved.options.host ?? '') ||
      String(draft.options.port ?? 22) !== String(saved.options.port ?? 22)
    )
  })

  /** What the field draws. A draft and an edited address outrank the read,
   *  because neither is an answer about the address on screen. */
  const methodFieldState = createMemo<HostModeState>(() => {
    const draft = editing()
    if (!draft || !savedHostProfile()) return { kind: 'draft' }
    if (hostAddressChanged()) return { kind: 'addressChanged' }
    return hostModeState()
  })

  /** Whether the field can be written at all: the read answered and this
   *  machine has a key to write the answer under. */
  const methodSettable = (): boolean => {
    const state = methodFieldState()
    return state.kind === 'ready' && state.hostKnown
  }

  /** The value the control shows. Every state that cannot be set shows the
   *  effective value — auto — rather than hiding the control (frame 2). The
   *  loading state has no value to show and paints its placeholder. */
  const methodValue = (): string =>
    methodFieldState().kind === 'loading' ? '' : methodSettable() ? hostModeChoice() : 'auto'

  /** The sentence under the field. A known machine's own description names it;
   *  every other state says what makes the field settable, or that the read
   *  failed (frames 1–3). */
  const methodDescription = createMemo((): string | undefined => {
    const state = methodFieldState()
    switch (state.kind) {
      case 'ready': {
        if (!state.hostKnown) {
          return t(
            'connections.editor.methodUnknownHost',
            'Connect to this machine before changing its integration method here.',
          )
        }
        const host = savedHostProfile()?.options.host ?? ''
        return `${t('connections.editor.methodHostDescHead', 'Set for the machine')} ${host}${t(
          'connections.editor.methodHostDescTail',
          ', not for this connection: every tab to it opens this way, from any saved connection or a typed ssh.',
        )}`
      }
      case 'addressChanged':
        return t(
          'connections.editor.methodAddressChanged',
          'Save the connection to see the method for the new address.',
        )
      case 'draft':
        return t(
          'connections.editor.methodUnknownHost',
          'Connect to this machine before changing its integration method here.',
        )
      case 'loading':
      case 'readFailed':
        return undefined
    }
  })

  /** The field's error: the failed read's reason, or the failed write's — a
   *  write failure is what the split-outcome Save leaves behind (frame 4). */
  const methodError = createMemo((): string | undefined => {
    const write = hostModeWriteError()
    if (write !== undefined) {
      return `${t('connections.editor.methodNotSavedHead', 'Not saved:')} ${write}`
    }
    const state = methodFieldState()
    if (state.kind === 'readFailed') {
      return `${t(
        'connections.editor.methodReadFailedHead',
        "Could not read this machine's method:",
      )} ${state.reason}`
    }
    return undefined
  })

  /** The line that says when the change lands. Shown only while the choice
   *  differs from the record: a hint that is always there is a hint nobody
   *  reads (interface-rules.md). */
  const methodChangeHint = createMemo((): string | undefined => {
    const state = methodFieldState()
    if (state.kind !== 'ready' || !state.hostKnown) return undefined
    if (hostModeChoice() === state.stored) return undefined
    return t(
      'connections.editor.methodChangeHint',
      'Applies when you save. New tabs to this machine open with it; a shell already open keeps its method until you reopen it.',
    )
  })

  /** Read the host's method for the connection being edited — when the editor
   *  opens and on Retry, never on a selection. A draft names no connection, so
   *  there is nothing to ask. A slow answer for a dialog that has since opened
   *  another connection is dropped rather than painted over the newer one. */
  async function loadHostMode(owner: EditorOpening, profile: SSHProfile): Promise<void> {
    const request = ++owner.hostModeRequest
    whileOpen(owner, () => {
      setHostModeWriteError(undefined)
      setHostModeChoice('auto')
      setHostModeState({ kind: profile.id ? 'loading' : 'draft' })
    })
    if (!profile.id) return
    try {
      const answer = await props.client.hostMode(profile.id)
      whileOpen(owner, () => {
        if (request !== owner.hostModeRequest) return
        setHostModeChoice(answer.mode)
        setHostModeState({ kind: 'ready', stored: answer.mode, hostKnown: answer.hostKnown })
      })
    } catch (err) {
      const reason = (err as Error).message
      log.error('Could not read the host integration method', {
        profileId: profile.id,
        message: reason,
      })
      whileOpen(owner, () => {
        if (request === owner.hostModeRequest) setHostModeState({ kind: 'readFailed', reason })
      })
    }
  }

  /** Retry re-reads only — it never writes, and it needs no other field. */
  function retryHostMode() {
    const profile = editing()
    const owner = opening
    if (profile && owner) void loadHostMode(owner, profile)
  }

  /** The chosen method, when it differs from the host's record and the field
   *  can be written at all. Null is "nothing to write": an unread field, a
   *  draft, an edited address and an unchanged choice all answer nothing, and
   *  a Save that wrote one of them would be writing under a guessed key or
   *  writing a value nobody read (frames 2–3). */
  function pendingHostMode(profileId: string): HostMode | null {
    // The value submitted belongs to the connection that was on screen when
    // Save was pressed. If the editor has since moved on, there is nothing to
    // write — and reading the live field anyway would write B's choice to A's
    // host record.
    if (editing()?.id !== profileId) return null
    const state = methodFieldState()
    if (state.kind !== 'ready' || !state.hostKnown) return null
    const chosen = hostModeChoice()
    return chosen === state.stored ? null : chosen
  }

  function showHostMethodFailure(profile: SSHProfile, mode: HostMode, reason: string) {
    const method = HOST_MODES.find((entry) => entry.value === mode)!
    const methodName = t(method.labelKey, method.labelFallback)
    showToast({
      level: 'warning',
      message: t(
        'connections.toasts.methodRecovery',
        'Integration method "{method}" for "{name}" ({host}) was not saved: {reason}. Open "{name}", choose "{method}" again in Advanced → Integration method and press Save Connection.',
        { method: methodName, name: profile.name, host: profile.options.host, reason },
      ),
    })
  }

  /** Operation results outlive their opening; only field effects belong to it. */
  async function saveHostMode(
    owner: EditorOpening,
    submitted: SSHProfile,
    mode: HostMode | null,
  ): Promise<'ok' | 'failed'> {
    if (mode === null) return 'ok'
    const profile = { ...submitted, options: { ...submitted.options } }
    const request = ++owner.hostModeRequest
    try {
      await props.client.setHostMode(profile.id, mode)
      if (request !== owner.hostModeRequest)
        log.warn('dropping a stale host-method write', { profileId: profile.id, request })
      whileOpen(owner, () => {
        if (request !== owner.hostModeRequest) return
        const state = untrack(methodFieldState)
        if (state.kind === 'ready')
          setHostModeState({ kind: 'ready', stored: mode, hostKnown: state.hostKnown })
        setHostModeWriteError(undefined)
      })
      return 'ok'
    } catch (err) {
      const reason = (err as Error).message
      log.error('Could not save the host integration method', {
        profileId: profile.id,
        mode,
        message: reason,
      })
      whileOpen(owner, () => {
        if (request !== owner.hostModeRequest) return
        setHostModeWriteError(reason)
        setProfileSection('advanced')
        document.getElementById('profile-integration-method')?.focus()
      })
      showHostMethodFailure(profile, mode, reason)
      return 'failed'
    }
  }

  function closeEditor(owner: EditorOpening) {
    if (owner !== opening) return
    abortOpening?.()
    abortOpening = undefined
    opening = null
    owner.settlePasswordAsk?.(undefined)
    owner.settlePasswordAsk = undefined
    setDialogOpen(false)
    setAddMore(false)
    setEditing(null)
    setHostModeState({ kind: 'draft' })
    setHostModeChoice('auto')
    setHostModeWriteError(undefined)
    setProfilePasswordOpen(false)
    setProfilePasswordValue('')
    setMintedPasswordNames(new Map())
    setDirtyFields(new Set<string>())
    setProfileMoveImpact(null)
    setProfileKeyMode(DEFAULT_KEY_MODE)
    setProfileKeyText('')
    setProfileKeyFingerprint(undefined)
    setProfileKeyTextError(undefined)
  }

  // ── Validation ──────────────────────────────────────────────────────────

  const formProfile = createMemo<SSHProfile | null>(() => {
    return editing()
  })

  /** What the draft in the editor would duplicate (ALX-3576 §4). The profile
   *  list is the truth for a saved destination and a reused name; the live
   *  ~/.ssh/config aliases — the same read Quick Connect uses — answer the
   *  "this would shadow an alias" half. Computed from what is already loaded:
   *  nothing here asks the backend again. */
  const collisions = createMemo(() => {
    const draft = formProfile()
    if (!draft) return {}
    const listed = profiles()
    const confirmed = opening?.confirmedCopies?.filter(
      (copy) => !listed.some((p) => p.id === copy.id),
    )
    return findConnectionCollisions(draft, [...listed, ...(confirmed ?? [])], sshAliases())
  })

  const credentialFields = [
    'user',
    'auth',
    'passwordSecret',
    'keyPath',
    'keySecret',
    'keyPassphraseSecret',
  ] as const

  const [resolvedDraft, setResolvedDraft] = createSignal<Record<string, unknown>>()
  type CredentialInput = 'user' | 'keyPath'
  const [clearedCredentialInputs, setClearedCredentialInputs] = createSignal(
    new Set<CredentialInput>(),
  )

  const draftCredentials = createMemo(
    (previous?: {
      owner: EditorOpening
      group: string
      options: Partial<SSHProfile['options']>
    }) => {
      const draft = editing()
      const owner = opening
      if (!draft || !owner) return undefined
      const group = draft.group ?? ''
      const options = Object.fromEntries(credentialFields.map((key) => [key, draft.options[key]]))
      if (
        previous?.owner === owner &&
        previous.group === group &&
        credentialFields.every((key) => previous.options[key] === options[key])
      )
        return previous
      return { owner, group, options }
    },
  )

  createEffect(() => {
    const draft = draftCredentials()
    if (!draft) return
    const { owner } = draft
    // Keep the last preview on screen while the current request is pending.
    // Clearing it would unmount the authentication controls mid-edit.
    const preview: NonNullable<EditorOpening['preview']> = {
      ready: false,
      completion: props.client
        .previewDraft(draft.group, draft.options)
        .then((values) => {
          if (owner !== opening || owner.preview !== preview) return false
          setResolvedDraft(values)
          if (!owner.keyModePicked && !untrack(profileKeyText)) {
            showCredentialKeyMode(untrack(editing)!)
          }
          preview.ready = true
          return true
        })
        .catch((err: unknown) => {
          if (owner === opening && owner.preview === preview) {
            log.error('Failed to resolve SSH defaults', { message: (err as Error).message })
            showToast({
              level: 'danger',
              message: t(
                'connections.auth.previewFailed',
                'Could not load SSH defaults. Select the group again or reopen the connection.',
              ),
            })
          }
          return false
        }),
    }
    owner.preview = preview
  })

  function showCredentialKeyMode(profile: SSHProfile) {
    const key =
      profile.options.keySecret || profile.options.keyPath ? profile.options : resolvedDraft()
    setProfileKeyMode(key?.keySecret ? 'secret' : key?.keyPath ? 'path' : DEFAULT_KEY_MODE)
  }

  /** Both inputs and validators read the same effective value (nocx-a88r). */
  function fieldValue(key: string): unknown {
    const draft = editing()
    if (!draft) return undefined
    const dirty = dirtyFields()
    const own = (draft.options as unknown as Record<string, unknown>)[key]
    if (key === 'passwordSecret' && profilePasswordValue()) return undefined
    if (own !== undefined && own !== null) return own
    if (credentialFields.some((field) => field === key)) return resolvedDraft()?.[key]
    if (dirty.has(key)) return undefined
    const resolved = resolvedDraft()?.[key]
    if (resolved !== undefined) return resolved
    const eff = effectiveData()[draft.id]?.fields[key]
    if (eff !== undefined) return eff.value
    return undefined
  }

  /** The resolved value as text — the shape the validators judge. A value
   *  that is neither string nor number (an object, a bare boolean) is not
   *  text a rule can judge, so it reads as empty. */
  function fieldText(key: string): string {
    const v = fieldValue(key)
    if (typeof v === 'string') return v
    if (typeof v === 'number') return String(v)
    return ''
  }
  // Where each rule's control lives, and which Tabs section holds it. Rule
  // keys are logical names (`host`, `port`); the control ids are `profile-*`.
  // The forwards list has no single focusable control — its error is a
  // row-level message under the list — so it maps to no id, and the gate says
  // it could not focus rather than pretend it did. A control on an unopened
  // panel is NOT in the DOM (inactive panels carry `hidden`), which is why
  // the gate's reveal hook must open the section before focusing.
  const PROFILE_CONTROL_ID: Record<string, string | undefined> = {
    name: 'profile-name',
    host: 'profile-host',
    port: 'profile-port',
    keepaliveInterval: 'profile-keepalive-interval',
    readyTimeout: 'profile-ready-timeout',
    forwards: undefined,
  }
  const PROFILE_SECTION: Record<string, string> = {
    name: 'general',
    host: 'general',
    port: 'general',
    key: 'auth',
    keepaliveInterval: 'advanced',
    readyTimeout: 'advanced',
    forwards: 'forwards',
  }

  // Copies keep an unset port inherited from their group or the application default.
  const copyDraft = () => editing()?.id === '' && opening?.confirmedCopies !== undefined

  const profileValidation = createFormValidation(
    {
      // Not kit `required`/`nonNegativeInteger`: those hardcode the English
      // word order ("X is required"), which cannot be reassembled for
      // Russian. Each rule is one whole-sentence catalogue key instead; en
      // stays byte-identical.
      name: () => {
        const name = (formProfile()?.name ?? '').trim()
        if (name === '') return t('connections.editor.nameRequired', 'Name is required')
        // A full visual clone — the same destination under the same name — is
        // the one case the editor refuses, and it refuses it on the field that
        // can fix it. A different name or a different destination saves: two
        // profiles on one host with their own keys or groups are legitimate.
        if (collisions().cloneOf) {
          return t(
            'connections.collision.cloneBlocked',
            'Choose a different name or edit the existing connection',
          )
        }
        return undefined
      },
      host: () =>
        combine(
          (value) =>
            value.trim() === ''
              ? t('connections.editor.hostRequired', 'Host is required')
              : undefined,
          hostname(),
        )(formProfile()?.options.host ?? ''),
      port: () => {
        const value = fieldText('port')
        if (value.trim() === '' && !copyDraft())
          return t('connections.editor.portRequired', 'Port is required')
        return portRule()(value)
      },
      // A Public Key connection with no key is a dead end: nothing to offer
      // at connect time. The key may come from a stored secret, a path, or
      // pasted material — whichever it is, a missing key blocks save.
      key: () => {
        if (fieldText('auth') !== 'publicKey') return undefined
        if (fieldValue('keySecret') || fieldValue('keyPath')) return undefined
        if (suppliesMaterial(profileKeyMode()) && profileKeyText()) return undefined
        return 'Choose a private key: a file, a path, pasted material, or a stored secret'
      },
      keepaliveInterval: () =>
        String(formProfile()?.options.keepaliveInterval ?? '').trim() === '' ||
        /^\d+$/.test(String(formProfile()?.options.keepaliveInterval ?? '').trim())
          ? undefined
          : t('connections.editor.keepaliveInvalid', 'Keepalive interval must be a whole number'),
      readyTimeout: () =>
        String(formProfile()?.options.readyTimeout ?? '').trim() === '' ||
        /^\d+$/.test(String(formProfile()?.options.readyTimeout ?? '').trim())
          ? undefined
          : t('connections.editor.readyTimeoutInvalid', 'Ready timeout must be a whole number'),
      // The stored forwards must be a list the connect-time replay accepts —
      // the editor and the backend ask the same question (firstForwardError
      // mirrors ValidForwards). An invalid row blocks save, never ships.
      forwards: () => {
        const rows = formProfile()?.options.forwards
        if (!rows || rows.length === 0) return undefined
        return firstForwardError(rows)
      },
    },
    {
      // The key material editor's focusable inputs carry the mode's suffix
      // (`profile-key-path` / `profile-key-text`); in secret or file mode
      // there is no text control to focus.
      controlId: (field) => {
        if (field === 'key') {
          if (profileKeyMode() === 'path') return 'profile-key-path'
          if (profileKeyMode() === 'material') return 'profile-key-text'
          return undefined
        }
        return PROFILE_CONTROL_ID[field]
      },
    },
  )

  // The one kit-owned answer to "how a form refuses a submit": reveal every
  // failing field, focus the first one, and announce how many need attention.
  // A failing field may live on an unopened panel — keepalive fields and the
  // forwards list are not in the DOM until their section is shown, so the
  // reveal hook opens the panel holding the field before focus is attempted.
  function profileGate(owner: EditorOpening): Promise<boolean> {
    // The kit may suspend for section reveal. Its later verdict must still describe
    // the submitted values, not a replacement opening's reactive validation.
    const valid = profileValidation.valid()
    const first = profileValidation.firstErrorField()
    const message = profileValidation.firstError()
    const count = profileValidation.errorCount()
    const controlId = first === undefined ? undefined : profileValidation.controlId(first)
    return createSubmitGate(
      {
        ...profileValidation,
        valid: () => valid,
        firstErrorField: () => first,
        firstError: () => message,
        errorCount: () => count,
        controlId: () => {
          let target: string | undefined
          whileOpen(owner, () => {
            target = controlId
          })
          return target
        },
      },
      {
        reveal: (field) => whileOpen(owner, () => setProfileSection(PROFILE_SECTION[field])),
      },
    )()
  }

  // ── Save / delete / connect ────────────────────────────────────────────

  async function saveProfile(owner: EditorOpening, profile: SSHProfile): Promise<void> {
    const preview = owner.preview
    if (
      !preview ||
      (!preview.ready &&
        (!(await preview.completion) ||
          owner !== opening ||
          preview !== owner.preview ||
          editing() !== profile))
    )
      return
    // All editor inputs belong to the press of Save, not its continuation.
    const isNew = !profile.id || !profiles().some((x) => x.id === profile.id)
    if (!isNew) return saveProfileOnce(owner, profile, false)
    // A connection that does not exist yet is created ONCE. A second press
    // used to start its own operation: both waited on the same vault write and
    // then each called createProfile, and the server mints a fresh ID per call,
    // so one new connection became two. The guard is not on the mint — that was
    // already shared — but on everything that follows it, which is what makes
    // the second press a join instead of a duplicate.
    if (owner.creating) return owner.creating
    const operation = saveProfileOnce(owner, profile, true)
    owner.creating = operation
    try {
      await operation
    } finally {
      if (owner.creating === operation) owner.creating = undefined
    }
  }

  async function saveProfileOnce(
    owner: EditorOpening,
    profile: SSHProfile,
    isNew: boolean,
  ): Promise<void> {
    profile = { ...profile, options: { ...profile.options } }
    const keyText = profileKeyText()
    const keyMode = profileKeyMode()
    const dirty = new Set(dirtyFields())
    const hostMethod = pendingHostMode(profile.id)
    const repeat = isNew && addMore()
    const origProfile = profiles().find((p) => p.id === profile.id)
    if (origProfile && origProfile.group !== profile.group) dirty.add('group')
    const gate = profileGate(owner)
    // Start the mint on the submitted opening, just like a press of the
    // field's lock. Save itself persists the binding after the vault answers.
    const auth = fieldText('auth')
    const password = profilePasswordValue()
    if (
      profileValidation.valid() &&
      (auth === '' || auth === 'password') &&
      password &&
      owner.pendingMints.size === 0
    ) {
      void mintProfilePassword(owner, password, false)
    }
    const pendingMints = [...owner.pendingMints]
    if (!(await gate)) return
    const minted = await Promise.all(pendingMints)
    for (const entry of minted) {
      if (!entry) return
      profile.options.passwordSecret = entry.id
      dirty.add('passwordSecret')
    }

    // Key material save (publicKey paste/upload mode)
    if (auth === 'publicKey' && suppliesMaterial(keyMode) && keyText) {
      const generatedName = generatedSecretName(
        'private-key',
        profile.options.user,
        profile.options.host,
      )
      const saveKeymat = () => props.client.saveKeyMaterial(keyText, generatedName)
      let result: { row: string; fingerprint: string; passphraseWanted: boolean } | null = null
      const run = async () => {
        result = await saveKeymat()
      }
      try {
        if (props.vaultController) {
          await props.vaultController.saveSecretWithVault(run, 'save this key')
        } else {
          await run()
        }
      } catch (err) {
        if (err instanceof VaultOperationCancelledError) {
          return
        }
        if (
          err instanceof RpcError &&
          typeof err.data === 'object' &&
          err.data &&
          'reason' in err.data &&
          err.data.reason === 'invalid-key'
        ) {
          // Both, and neither alone is enough. The field error marks WHICH
          // control is wrong and survives on screen while it is corrected; the
          // toast is what makes the press of Create visibly do something —
          // without it the button appeared inert, which is how this was
          // reported. The backend's own sentence is used rather than a generic
          // one: it distinguishes a public key from a corrupt file from a
          // PEM-encrypted key needing conversion.
          const detail = (err as Error).message
          whileOpen(owner, () => setProfileKeyTextError(detail))
          showToast({
            level: 'danger',
            message: `${t('connections.toasts.saveKeyFailedHead', 'Could not save the key:')} "${profile.name}": ${detail}`,
          })
          log.error('Invalid key material', { message: detail })
          return
        }
        const message = (err as Error).message
        log.error('Failed to save key material', { message })
        showToast({
          level: 'danger',
          message: `${t('connections.toasts.saveKeyFailedHead', 'Could not save the key:')} "${profile.name}": ${message}`,
        })
        return
      }
      const saved = result!
      whileOpen(owner, () => setProfileKeyFingerprint(saved.fingerprint))
      let keyPassphraseRow: string | undefined
      if (saved.passphraseWanted) {
        let ask = Promise.resolve<{ saved: boolean; row?: string }>({ saved: false })
        whileOpen(owner, () => {
          ask = askKeyPassphrase(
            saved.row,
            loginLabel(profile.options.user, profile.options.host),
            secretNameFor('key-passphrase', loginLabel(profile.options.user, profile.options.host)),
          )
        })
        const outcome = await ask
        if (outcome.saved && outcome.row) keyPassphraseRow = outcome.row
      }
      // Continue with the minted rows on this operation’s snapshot.
      profile = {
        ...profile,
        options: {
          ...profile.options,
          keySecret: saved.row,
          keyPath: undefined,
          ...(keyPassphraseRow ? { keyPassphraseSecret: keyPassphraseRow } : {}),
        },
      }
      dirty.add('keySecret')
      if (keyPassphraseRow) dirty.add('keyPassphraseSecret')
      whileOpen(owner, () => {
        setEditing(profile)
        setProfileKeyText('')
        setDirtyFields(new Set(dirty))
      })
    }

    const hasBindings = !!(
      profile.options.passwordSecret ||
      profile.options.keySecret ||
      profile.options.keyPassphraseSecret
    )
    // Saving a profile that names vault secrets IS a vault access: while the
    // vault is sealed the user must be asked to unlock, never silently
    // allowed to bind rows the vault cannot currently back (the backend
    // resolves the row even when sealed, which is exactly the silent path
    // this closes).
    let persisted: SSHProfile | null = null
    const persist = async (): Promise<void> => {
      if (isNew) {
        persisted = await props.client.createProfile(profile)
      } else {
        persisted = await props.client.updateProfile(profile)
      }
    }
    const persistGuarded = async (): Promise<SSHProfile> => {
      if (hasBindings && props.vaultController) {
        await props.vaultController.saveSecretWithVault(persist, 'use a saved secret')
        return persisted!
      }
      await persist()
      return persisted!
    }

    if (isNew) {
      try {
        if (hasBindings && owner.confirmedCopies && props.vaultController) {
          // Profile writes can resolve row handles while the vault is locked.
          await props.vaultController.requireUnsealed('use a saved secret')
          if (owner.signal.aborted) return
        }
        const saved = await persistGuarded()
        whileOpen(owner, () => {
          closeEditor(owner)
          if (repeat) {
            duplicateProfile(saved, [...(owner.confirmedCopies ?? []), saved])
            setAddMore(true)
          }
        })
        await loadAll()
        void loadSessionStatuses()
        await loadEffective([saved.id])
        showToast({
          level: 'success',
          message: `${t('connections.toasts.saved', 'Saved')} "${saved.name}"`,
        })
      } catch (err) {
        if (err instanceof VaultOperationCancelledError) return
        const message = (err as Error).message
        log.error('Failed to save', { message })
        showToast({
          level: 'danger',
          message: `${t('connections.toasts.saveFailedHead', 'Could not save the connection:')} "${profile.name}": ${message}`,
        })
      }
      return
    }

    // Switching key input modes can clear an already absent path. Only a
    // real path change needs the full update (keyPath has no patch route).
    if (profile.options.keyPath === origProfile?.options.keyPath) dirty.delete('keyPath')
    const route = decideSaveRoute(profile, dirty)

    switch (route.kind) {
      case 'noop':
        // Nothing about the connection changed — unless its HOST's method
        // did. That is a change like any other and lives in the other store,
        // so Save writes it even when the profile needs no write (frame 4).
        // A failed write has already surfaced its warning independently of
        // the editor; only a live successful continuation closes the dialog.
        if ((await saveHostMode(owner, profile, hostMethod)) !== 'ok') return
        whileOpen(owner, () => {
          if (untrack(hostModeWriteError) === undefined) closeEditor(owner)
        })
        if (hostMethod !== null) {
          await loadAll()
          await loadEffective([profile.id])
          void loadSessionStatuses()
          showToast({
            level: 'success',
            message: `${t('connections.toasts.saved', 'Saved')} "${profile.name}"`,
          })
        }
        return

      case 'update':
        try {
          const saved = await persistGuarded()
          const methodResult = await saveHostMode(owner, saved, hostMethod)

          if (methodResult === 'failed') {
            // The profile is saved but the method is not. Its operation has
            // reported the failure; refresh the list without a second outcome.
            await loadAll()
            void loadSessionStatuses()
            return
          }
          whileOpen(owner, () => {
            if (untrack(hostModeWriteError) === undefined) closeEditor(owner)
          })
          await loadAll()
          await loadEffective([saved.id])
          void loadSessionStatuses()
          showToast({
            level: 'success',
            message: `${t('connections.toasts.saved', 'Saved')} "${saved.name}"`,
          })
        } catch (err) {
          const message = (err as Error).message
          log.error('Failed to save', { message })
          showToast({
            level: 'danger',
            message: `${t('connections.toasts.saveFailedHead', 'Could not save the connection:')} "${profile.name}": ${message}`,
          })
        }
        return

      case 'patch':
        try {
          // JSON drops undefined values. Send explicit unsets to remove
          // stored overrides, including a legacy empty login or Auto method.
          const unset = Object.keys(route.patchSet).filter(
            (key) => route.patchSet[key] === undefined,
          )
          const set = Object.fromEntries(
            Object.entries(route.patchSet).filter(([, value]) => value !== undefined),
          )
          const params = { id: profile.id, set, ...(unset.length ? { unset } : {}) }
          const eff = await (Object.keys(set).some((k) =>
            ['options.passwordSecret', 'options.keySecret', 'options.keyPassphraseSecret'].includes(
              k,
            ),
          ) && props.vaultController
            ? (async () => {
                let out: EffectiveProfileDTO
                const client = props.client
                await props.vaultController!.saveSecretWithVault(async () => {
                  out = await client.patchProfile(params)
                }, 'use a saved secret')
                return out!
              })()
            : props.client.patchProfile(params))
          setEffectiveData((prev) => ({ ...prev, [profile.id]: eff }))
          const methodResult = await saveHostMode(owner, profile, hostMethod)

          await loadAll()
          await loadEffective([profile.id])
          void loadSessionStatuses()
          if (methodResult === 'failed') return
          whileOpen(owner, () => {
            if (untrack(hostModeWriteError) === undefined) closeEditor(owner)
          })
          showToast({
            level: 'success',
            message: `${t('connections.toasts.saved', 'Saved')} "${profile.name}"`,
          })
        } catch (err) {
          const message = (err as Error).message
          log.error('Failed to save', { message })
          showToast({
            level: 'danger',
            message: `${t('connections.toasts.saveFailedHead', 'Could not save the connection:')} "${profile.name}": ${message}`,
          })
        }
        return
    }
  }

  async function computeMoveImpact(owner: EditorOpening, profileId: string, targetGroupId: string) {
    whileOpen(owner, () => setProfileMoveImpact(null))
    try {
      const request = props.client.moveImpact({ profileIds: [profileId], targetGroupId })
      owner.moveImpact = request
      const result = await request
      whileOpen(owner, () => {
        if (owner.moveImpact === request) setProfileMoveImpact(result)
      })
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to compute move impact', { message })
    }
  }

  async function deleteProfile(owner: EditorOpening, profile: SSHProfile) {
    profile = { ...profile, options: { ...profile.options } }
    if (
      !(await showConfirm(
        `${t('connections.editor.deleteConfirmHead', 'Delete')} "${profile.name}"?`,
        confirmLabels(
          t('connections.editor.deleteConfirmOk', 'Delete'),
          t('connections.common.cancel', 'Cancel'),
          { danger: true },
        ),
      ))
    )
      return
    try {
      await props.client.deleteProfile(profile.id)
      whileOpen(owner, () => closeEditor(owner))
      await loadAll()
      void loadSessionStatuses()
      showToast({
        level: 'success',
        message: `${t('connections.toasts.deleted', 'Deleted')} "${profile.name}"`,
      })
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to delete profile', { message })
      showToast({
        level: 'danger',
        message: `${t('connections.toasts.deleteFailedHead', 'Could not delete')} "${profile.name}": ${message}`,
      })
    }
  }

  // ── Derived data ──────────────────────────────────────────────────────

  const jumpServerProfiles = createMemo(() => profiles().filter((p) => p.options.canBeJumpServer))

  // ── Filtered + grouped list ──────────────────────────────────────────

  const filterText = createMemo(() => searchQuery().trim())
  const filteredProfiles = createMemo(() => {
    const q = filterText().toLowerCase()
    if (!q) return profiles()
    return profiles().filter(
      (p) =>
        p.name.toLowerCase().includes(q) ||
        p.options.host.toLowerCase().includes(q) ||
        (p.options.user || '').toLowerCase().includes(q),
    )
  })

  const tree = createMemo(() => buildGroupTree(groups()))

  const ungrouped = createMemo(() =>
    filteredProfiles().filter((p) => !p.group || !groups().some((g) => g.id === p.group)),
  )

  /** The name a jump server is known by. A profile may name it by id or by
   *  name (the field accepts both); the list says the name, and an unresolved
   *  value is shown as it was typed rather than dropped. */
  function jumpHostName(p: SSHProfile): string | undefined {
    const jump = p.options.jumpHost
    if (!jump) return undefined
    const target = profiles().find((x) => x.id === jump) ?? profiles().find((x) => x.name === jump)
    return target?.name ?? jump
  }

  // Two saved connections made by the same key file on one destination read as
  // the same row once the auth method is what the badge says. The key's name is
  // the one fact that tells them apart, so it is added to the meta line exactly
  // when a destination holds more than one Key file profile (ALX-3576 §2).
  const keyFileTargets = createMemo(() => {
    const counts = new Map<string, number>()
    for (const p of filteredProfiles()) {
      if (!describeHostAuth(p).detail) continue
      const key = connectionTargetKey(p.options)
      if (key === '') continue
      counts.set(key, (counts.get(key) ?? 0) + 1)
    }
    return new Set([...counts].filter(([, n]) => n > 1).map(([key]) => key))
  })

  // Index each result once, so updating the headings and rows on every
  // keystroke doesn't scan the whole list for each group.
  const profilesByGroup = createMemo(() => {
    const byGroup = new Map<string, SSHProfile[]>()
    for (const profile of filteredProfiles()) {
      if (!profile.group) continue
      const members = byGroup.get(profile.group)
      if (members) members.push(profile)
      else byGroup.set(profile.group, [profile])
    }
    return byGroup
  })

  // ── Row render helpers ───────────────────────────────────────────────
  function renderRow(p: SSHProfile) {
    const status = () => sessionStatuses()[p.id]
    const isTesting = () => probeBusy().has(p.id)
    const auth = () => describeHostAuth(p)
    // The name is the record's identity and the badge says HOW it connects;
    // the old pair was the host twice and `SSH` on every row, which is what
    // made two profiles on one host indistinguishable (ALX-3576 §2).
    const meta = () => {
      const parts = [connectionAddress(p.options)]
      const jump = jumpHostName(p)
      if (jump) parts.push(`${t('connections.list.via', 'via')} ${jump}`)
      const detail = auth().detail
      if (detail && keyFileTargets().has(connectionTargetKey(p.options))) parts.push(detail)
      return parts.join(' · ')
    }
    // The row's status: the kit's dot + text, the connections idiom. A live
    // session is the ok tone; a disconnected one is neutral — a state that
    // has nothing to say in colour. The last-used date rides the same
    // sentence, one row, one status.
    const statusLine = () => {
      const st = status()
      if (!st) return undefined
      const lastUsed = st.lastUsed
        ? ` ${t('connections.list.lastUsed', '· last used')} ${new Date(st.lastUsed).toLocaleDateString()}`
        : ''
      return {
        tone: st.live ? ('ok' as const) : ('neutral' as const),
        text: `${st.live ? t('connections.list.connected', 'Connected') : t('connections.list.disconnected', 'Disconnected')}${lastUsed}`,
      }
    }
    return (
      <RecordRow
        title={p.name}
        kind={{ label: auth().label, tone: auth().tone, description: auth().detail }}
        meta={meta()}
        status={statusLine()}
        actions={
          <>
            <IconButton
              size="sm"
              title={t('connections.actions.edit', 'Edit')}
              ariaLabel={`${t('connections.actions.edit', 'Edit')} ${p.name}`}
              onClick={() => openEditDialog(p)}
            >
              <PencilIcon />
            </IconButton>
            <IconButton
              size="sm"
              title={t('connections.actions.duplicate', 'Duplicate')}
              ariaLabel={`${t('connections.actions.duplicate', 'Duplicate')} ${p.name}`}
              onClick={() => duplicateProfile(p)}
            >
              <CopyIcon />
            </IconButton>
            <Button
              variant="ghost"
              size="sm"
              disabled={isTesting()}
              onClick={() => void handleTest(p)}
              ariaLabel={`${t('connections.actions.testConnectionTo', 'Test connection to')} ${p.name}`}
            >
              <CheckCircleIcon />
              {isTesting()
                ? t('connections.actions.testing', 'Testing...')
                : t('connections.actions.test', 'Test')}
            </Button>
            <Button
              variant="ghost"
              size="sm"
              title={t('connections.actions.connect', 'Connect')}
              ariaLabel={`${t('connections.actions.connectTo', 'Connect to')} ${p.name}`}
              onClick={() => props.onConnect?.(p)}
            >
              <PlugIcon />
              {t('connections.actions.connect', 'Connect')}
            </Button>
          </>
        }
      />
    )
  }

  /** Every connection under this group, its subgroups included — the number
   *  the heading carries, so a collapsed group still says how much it holds. */
  function groupConnectionCount(node: TreeNode): number {
    return (
      (profilesByGroup().get(node.id)?.length ?? 0) +
      node.children.reduce((sum, child) => sum + groupConnectionCount(child), 0)
    )
  }

  function renderGroupSection(node: TreeNode) {
    // Solid's For keeps a section alive for the same tree node across queries.
    // Read both membership and visibility reactively, including for nested groups.
    const members = () => profilesByGroup().get(node.id) ?? []
    const count = createMemo(() => groupConnectionCount(node))
    const collapsed = () => collapsedGroups().has(node.id)
    const toggleCollapse = () => {
      setCollapsedGroups((prev) => {
        const next = new Set(prev)
        if (next.has(node.id)) next.delete(node.id)
        else next.add(node.id)
        return next
      })
    }
    return (
      <Show when={filterText() === '' || count() > 0}>
        <div
          class="cm-group-header"
          role="heading"
          aria-level={2}
          data-collapsed={collapsed() ? 'true' : 'false'}
        >
          <IconButton
            size="sm"
            title={
              collapsed()
                ? `${t('connections.group.expand', 'Expand')} ${t('connections.group.groupWord', 'group')}`
                : `${t('connections.group.collapse', 'Collapse')} ${t('connections.group.groupWord', 'group')}`
            }
            ariaLabel={`${collapsed() ? t('connections.group.expand', 'Expand') : t('connections.group.collapse', 'Collapse')} ${t('connections.group.groupWord', 'group')} ${node.name}`}
            aria-expanded={!collapsed()}
            onClick={toggleCollapse}
          >
            <ChevronDownIcon />
          </IconButton>
          <Caption>{node.name}</Caption>
          <span class="cm-group-count">{`(${count()})`}</span>
          <span class="cm-group-actions">
            <IconButton
              size="sm"
              title={t('connections.group.edit', 'Edit group')}
              ariaLabel={`${t('connections.group.edit', 'Edit group')} ${node.name}`}
              onClick={() => openGroupEditor(node)}
            >
              <PencilIcon />
            </IconButton>
            <IconButton
              size="sm"
              tone="danger"
              title={t('connections.group.delete', 'Delete group')}
              ariaLabel={`${t('connections.group.delete', 'Delete group')} ${node.name}`}
              onClick={() => confirmDeleteGroup(node)}
            >
              <TrashIcon />
            </IconButton>
          </span>
        </div>
        <Show when={!collapsed()}>
          <Show when={members().length === 0 && node.children.length === 0}>
            <p class="cm-group-empty">
              {t(
                'connections.group.empty',
                'No connections here yet — pick this group in a connection’s editor to move it in.',
              )}
            </p>
          </Show>
          <For each={members()}>{(p) => renderRow(p)}</For>
          <For each={node.children}>{(child) => renderGroupSection(child)}</For>
        </Show>
      </Show>
    )
  }
  // ── Dialog form (profile editor) ──────────────────────────────────────

  /**
   * The profile arrives as an ACCESSOR, and that is load-bearing rather than
   * a style choice.
   *
   * This function is called from a JSX insert position, so Solid wraps the
   * call in a computation and tracks whatever it reads. Taking the profile by
   * value meant reading `editing()` at the call site, so every keystroke —
   * each one writes a new profile object through setOption — invalidated that
   * computation and rebuilt the entire form. The input the user was typing
   * into was replaced by a new element mid-word: one character landed, focus
   * fell to `<body>`, and the next keystroke went nowhere. Measured in a
   * browser, not deduced: `document.activeElement` was `BODY` after one key.
   *
   * With an accessor, nothing is read when the form is built, so the call
   * runs once and only the individual bindings that read it re-run.
   */
  function renderProfileForm(profile: () => SSHProfile) {
    function setOption(key: keyof SSHProfile['options'], value: unknown) {
      const updated = { ...profile(), options: { ...profile().options, [key]: value } }
      setEditing(updated)
      setDirtyFields((prev: Set<string>) => {
        const next = new Set(prev)
        next.add(key)
        return next
      })
    }

    // ── Stored forwards (spec §8, D5) ──────────────────────────────────
    // The list is a single options field: every row edit rewrites it and
    // marks the field dirty, so the save route carries the whole list and
    // the backend patch replaces it wholesale.
    const forwards = (): ForwardSpec[] =>
      (fieldValue('forwards') as ForwardSpec[] | undefined) ?? []

    function updateForward(index: number, patch: Partial<ForwardSpec>) {
      const rows = forwards().map((r, i) => (i === index ? { ...r, ...patch } : r))
      setOption('forwards', rows)
    }

    function removeForward(index: number) {
      setOption(
        'forwards',
        forwards().filter((_, i) => i !== index),
      )
    }

    function addForward() {
      setOption('forwards', [
        ...forwards(),
        { direction: 'local', bindHost: '', bindPort: 0, destination: '' },
      ])
    }

    function renderForwardRow(row: () => ForwardSpec, index: number): JSX.Element {
      return (
        <div class="cm-forward-row">
          <Field
            for={`forward-${index}-direction`}
            label={t('connections.forward.direction', 'Direction')}
          >
            <Select
              value={row().direction}
              onChange={(v) => updateForward(index, { direction: v as ForwardDirection })}
              options={FORWARD_DIRECTIONS.map((d) => ({ value: d, label: d }))}
            />
          </Field>
          <TextField
            id={`forward-${index}-bindhost`}
            label={t('connections.forward.bindHost', 'Bind host')}
            value={row().bindHost ?? ''}
            placeholder="127.0.0.1"
            onInput={(v) => updateForward(index, { bindHost: v || undefined })}
          />
          <TextField
            id={`forward-${index}-bindport`}
            label={t('connections.forward.bindPort', 'Bind port')}
            type="number"
            min={0}
            value={row().bindPort != null ? String(row().bindPort) : '0'}
            onInput={(v) => {
              const n = parseInt(v, 10)
              updateForward(index, { bindPort: isNaN(n) ? 0 : n })
            }}
          />
          <Show when={row().direction !== 'dynamic'}>
            <TextField
              id={`forward-${index}-destination`}
              label={t('connections.forward.destination', 'Destination')}
              value={row().destination ?? ''}
              placeholder="host:port"
              onInput={(v) => updateForward(index, { destination: v })}
            />
          </Show>
        </div>
      )
    }

    function onNameChange(v: string) {
      const updated = { ...profile(), name: v }
      setEditing(updated)
      setDirtyFields((prev: Set<string>) => {
        const next = new Set(prev)
        next.add('name')
        return next
      })
    }

    // Clearing either text box is a local editing choice. The draft omits the
    // override, so the server can still resolve the inherited value for Save.
    const credentialInputValue = (key: CredentialInput) =>
      clearedCredentialInputs().has(key) ? '' : fvStr(key)
    function setCredentialInput(key: CredentialInput, value: string | undefined) {
      setClearedCredentialInputs((previous) => {
        const next = new Set(previous)
        if (value === undefined) next.add(key)
        else next.delete(key)
        return next
      })
      setOption(key, value)
    }
    const keyPathValue = () => credentialInputValue('keyPath')
    function useGroupCredentials() {
      if (opening) opening.keyModePicked = false
      setClearedCredentialInputs(new Set<CredentialInput>())
      for (const field of credentialFields) {
        if (profile().options[field] !== undefined) setOption(field, undefined)
      }
      setProfilePasswordValue('')
      setProfileKeyText('')
      setProfileKeyFingerprint(undefined)
      setProfileKeyTextError(undefined)
      showCredentialKeyMode(profile())
    }
    function handleKeyPathChange(v: string | undefined) {
      if (opening) opening.keyModePicked = true
      setCredentialInput('keyPath', v || undefined)
      // A path and a bound key secret are mutually exclusive (ADR-0017).
      setOption('keySecret', undefined)
    }

    const isSaved = () => !!profile().id && profiles().some((x) => x.id === profile().id)
    function fvStr(key: string): string {
      const v = fieldValue(key)
      if (typeof v === 'string') return v
      if (typeof v === 'number') return String(v)
      if (typeof v === 'boolean') return v ? 'true' : ''
      return ''
    }

    function fvNum(key: string): number {
      const v = fieldValue(key)
      return v != null && typeof v === 'number' ? v : 0
    }

    function fvBool(key: string): boolean {
      const v = fieldValue(key)
      return v === true
    }

    const jumpOptions = createMemo((): SelectOption[] =>
      jumpServerProfiles().map((p) => ({
        value: p.id,
        label: p.name,
      })),
    )
    const groupOptions = createMemo((): SelectOption[] =>
      groups().map((g) => ({
        value: g.id,
        label: g.name,
      })),
    )

    function fieldRow(field: string, textField: JSX.Element) {
      void field
      return <div class="cm-field-row">{textField}</div>
    }

    return (
      <div class="cm-form">
        <Tabs
          items={[
            {
              id: 'general',
              label: t('connections.editor.tabGeneral', 'General'),
              content: () => (
                <Stack>
                  <TextField
                    id="profile-name"
                    label={t('connections.editor.fieldName', 'Name')}
                    required
                    value={profile().name}
                    error={profileValidation.error('name')}
                    onInput={(v) => {
                      onNameChange(v)
                      profileValidation.answer('name', v)
                    }}
                    onBlur={() => profileValidation.touch('name')}
                  />
                  {fieldRow(
                    'host',
                    <TextField
                      id="profile-host"
                      label={t('connections.editor.fieldHost', 'Host')}
                      required
                      value={fvStr('host')}
                      error={profileValidation.error('host')}
                      onInput={(v) => {
                        setOption('host', v)
                        profileValidation.answer('host', v)
                      }}
                      onBlur={() => profileValidation.touch('host')}
                    />,
                  )}
                  {fieldRow(
                    'port',
                    <TextField
                      id="profile-port"
                      label={t('connections.editor.fieldPort', 'Port')}
                      required={!copyDraft()}
                      placeholder={
                        copyDraft() ? t('connections.editor.inherited', '— Inherited —') : undefined
                      }
                      value={copyDraft() ? fvStr('port') : fvNum('port')}
                      type="number"
                      error={profileValidation.error('port')}
                      onInput={(v) => {
                        const n = parseInt(v, 10)
                        setOption('port', copyDraft() && v === '' ? undefined : isNaN(n) ? 0 : n)
                        profileValidation.answer('port', v)
                      }}
                      onBlur={() => profileValidation.touch('port')}
                    />,
                  )}
                  <Show when={collisions().target}>
                    {(existing) => (
                      <StatusCard
                        tone="warning"
                        density="compact"
                        title={t(
                          'connections.collision.targetTitle',
                          'Connection to {target} already exists',
                          { target: connectionAddress(existing().options) },
                        )}
                        description={t(
                          'connections.collision.targetDescription',
                          'Saved as "{name}" ({auth}). Use a distinct name or group to tell them apart, or open the existing connection.',
                          {
                            name: existing().name,
                            auth: describeHostAuth(existing()).label,
                          },
                        )}
                        action={
                          <Button
                            variant="default"
                            size="sm"
                            onClick={() => openEditDialog(existing())}
                          >
                            {t('connections.collision.openExisting', 'Open existing')}
                          </Button>
                        }
                      />
                    )}
                  </Show>
                  <Show when={!collisions().target && collisions().name}>
                    {(existing) => (
                      <StatusCard
                        tone="warning"
                        density="compact"
                        title={t(
                          'connections.collision.nameTitle',
                          'A connection named "{name}" already exists',
                          { name: existing().name },
                        )}
                        description={t(
                          'connections.collision.nameDescription',
                          'Give this one a different name, or open the existing connection to change that one instead.',
                        )}
                        action={
                          <Button
                            variant="default"
                            size="sm"
                            onClick={() => openEditDialog(existing())}
                          >
                            {t('connections.collision.openExisting', 'Open existing')}
                          </Button>
                        }
                      />
                    )}
                  </Show>
                  <Show when={collisions().alias}>
                    {(alias) => (
                      <StatusCard
                        tone="neutral"
                        density="compact"
                        title={t(
                          'connections.collision.aliasTitle',
                          'Matches alias "{alias}" in ~/.ssh/config',
                          { alias: alias().alias },
                        )}
                        description={t(
                          'connections.collision.aliasDescription',
                          'Resolves to {target}. Saving this connection overrides the alias in Quick Connect.',
                          { target: aliasAddress(alias()) },
                        )}
                      />
                    )}
                  </Show>
                  <Field for="profile-group" label={t('connections.editor.fieldGroup', 'Group')}>
                    <Select
                      id="profile-group"
                      value={profile().group ?? ''}
                      onChange={(v) => {
                        const targetGroupId = v || ''
                        setEditing({ ...profile(), group: targetGroupId || undefined })
                        setDirtyFields((prev) => new Set(prev).add('group'))
                        if (isSaved()) {
                          const owner = opening
                          if (owner) void computeMoveImpact(owner, profile().id, targetGroupId)
                        }
                      }}
                      options={groupOptions()}
                      placeholder={t('connections.editor.noGroup', '— No group —')}
                    />
                  </Field>
                </Stack>
              ),
            },
            {
              id: 'auth',
              label: t('connections.editor.tabAuthentication', 'Authentication'),
              content: () => (
                <Stack>
                  <AuthenticationEditor
                    id="profile-auth"
                    authSuffix={
                      <Show when={profile().group}>
                        <Button variant="default" onClick={useGroupCredentials}>
                          {t('connections.auth.useGroup', 'Use group credentials')}
                        </Button>
                      </Show>
                    }
                    username={credentialInputValue('user')}
                    onUsernameChange={(value) => setCredentialInput('user', value)}
                    auth={fvStr('auth') as AuthMode}
                    onAuthChange={(value) => setOption('auth', value)}
                    passwordEntries={passwordEntries()}
                    vaultState={vaultState()}
                    passwordSource={profilePasswordSource()}
                    passwordDescription={t(
                      'connections.editor.passwordDescription',
                      'Save Connection stores the typed password. Use the lock to store it immediately.',
                    )}
                    // Save mints the typed password and stores the binding,
                    // so Auto is editable HERE and read-only where it is not.
                    passwordStoredBySave
                    passwordDraft={profilePasswordValue()}
                    onPasswordDraftChange={setProfilePasswordValue}
                    passwordSecret={fvStr('passwordSecret') || undefined}
                    onPasswordSecretChange={(value) => {
                      setOption('passwordSecret', value)
                      // A bound secret replaces any typed-but-unstored draft:
                      // the field is holding the reference now, and a literal
                      // left behind it would come back on the next unbind.
                      if (value !== undefined) setProfilePasswordValue('')
                    }}
                    publicKeyAction={
                      <Field
                        for="profile-key"
                        label={t('connections.editor.privateKey', 'Private Key')}
                        error={profileValidation.error('key')}
                      >
                        <KeyMaterialInput
                          id="profile-key"
                          mode={profileKeyMode()}
                          onModeChange={(value) => {
                            if (opening) opening.keyModePicked = true
                            const prev = profileKeyMode()
                            if (value === 'material') {
                              handleKeyPathChange(undefined)
                            } else if (prev === 'material') {
                              setProfileKeyText('')
                              setProfileKeyFingerprint(undefined)
                              setProfileKeyTextError(undefined)
                            }
                            if (value === 'secret') {
                              // Entering secret mode: the bound row replaces
                              // any typed/pasted material, and a path cannot
                              // stay set.
                              setProfileKeyText('')
                              setProfileKeyFingerprint(undefined)
                              setProfileKeyTextError(undefined)
                              setOption('keyPath', undefined)
                            } else if (prev === 'secret') {
                              setOption('keySecret', undefined)
                            }
                            if (value === 'path' || value === 'file') {
                              setProfileKeyText('')
                              setProfileKeyFingerprint(undefined)
                              setProfileKeyTextError(undefined)
                            }
                            setProfileKeyMode(value)
                          }}
                          secrets={
                            vaultOffersSecrets()
                              ? secretRows().filter((e) => e.kind === 'private-key')
                              : []
                          }
                          secretValue={fvStr('keySecret') || undefined}
                          onSecretChange={(v) => {
                            if (v) {
                              setOption('keySecret', v)
                              setOption('keyPath', undefined)
                              setProfileKeyText('')
                              setProfileKeyFingerprint(undefined)
                              setProfileKeyTextError(undefined)
                            } else {
                              setOption('keySecret', undefined)
                            }
                          }}
                          pathValue={keyPathValue()}
                          onPathChange={(v) => handleKeyPathChange(v || undefined)}
                          materialValue={profileKeyText()}
                          onMaterialChange={(v) => {
                            setProfileKeyText(v)
                            setProfileKeyTextError(undefined)
                          }}
                          error={profileKeyTextError()}
                          fingerprint={profileKeyFingerprint()}
                          openFileDialog={props.dialogClient?.openFileDialog.bind(
                            props.dialogClient,
                          )}
                        />
                      </Field>
                    }
                  />
                </Stack>
              ),
            },
            {
              id: 'advanced',
              label: t('connections.editor.tabAdvanced', 'Advanced'),
              content: () => (
                <Stack>
                  {fieldRow(
                    'keepaliveInterval',
                    <TextField
                      id="profile-keepalive-interval"
                      label={t(
                        'connections.editor.fieldKeepaliveInterval',
                        'Keepalive interval (ms)',
                      )}
                      value={fvNum('keepaliveInterval')}
                      type="number"
                      min={0}
                      error={profileValidation.error('keepaliveInterval')}
                      onInput={(v) => {
                        const n = parseInt(v, 10)
                        setOption('keepaliveInterval', isNaN(n) ? 0 : n)
                        profileValidation.answer('keepaliveInterval', v)
                      }}
                      onBlur={() => profileValidation.touch('keepaliveInterval')}
                    />,
                  )}
                  {fieldRow(
                    'readyTimeout',
                    <TextField
                      id="profile-ready-timeout"
                      label={t('connections.editor.fieldReadyTimeout', 'Ready timeout (ms)')}
                      value={fvNum('readyTimeout')}
                      type="number"
                      min={0}
                      error={profileValidation.error('readyTimeout')}
                      onInput={(v) => {
                        const n = parseInt(v, 10)
                        setOption('readyTimeout', isNaN(n) ? 0 : n)
                        profileValidation.answer('readyTimeout', v)
                      }}
                      onBlur={() => profileValidation.touch('readyTimeout')}
                    />,
                  )}
                  <Field
                    for="jump-host"
                    label={t('connections.editor.fieldJumpServer', 'Jump server')}
                  >
                    <div class="cm-field-row">
                      <Select
                        value={fvStr('jumpHost')}
                        onChange={(v) => setOption('jumpHost', v || undefined)}
                        options={jumpOptions()}
                        placeholder={t('connections.editor.none', '— None —')}
                      />
                    </div>
                  </Field>
                  <Field
                    for="port-discovery"
                    label={t('connections.editor.fieldPortDiscovery', 'Port discovery')}
                  >
                    <div class="cm-field-row">
                      <Select
                        value={fvStr('portDiscovery')}
                        onChange={(v) => setOption('portDiscovery', v || undefined)}
                        options={PORT_DISCOVERY_MODES.map((m) => ({ value: m, label: m }))}
                        placeholder={t('connections.editor.inherited', '— Inherited —')}
                      />
                    </div>
                  </Field>
                  {/* The method is the HOST's (ADR-727g63tr decision 1), so
                      the field says whose setting it is, shows the effective
                      value when it cannot be set yet, and writes on Save —
                      never on the selection. */}
                  <Field
                    for="profile-integration-method"
                    label={t('connections.editor.fieldIntegrationMethod', 'Integration method')}
                    description={methodDescription()}
                    error={methodError()}
                  >
                    <div class="cm-field-row">
                      <Select
                        id="profile-integration-method"
                        value={methodValue()}
                        onChange={(v) => {
                          setHostModeWriteError(undefined)
                          setHostModeChoice(v as HostMode)
                        }}
                        options={hostModeOptions()}
                        placeholder={
                          methodFieldState().kind === 'loading'
                            ? t('connections.editor.methodLoading', 'Loading…')
                            : undefined
                        }
                        disabled={!methodSettable()}
                        invalid={methodError() !== undefined}
                      />
                      <Show when={methodFieldState().kind === 'readFailed'}>
                        <Button variant="ghost" onClick={retryHostMode}>
                          {t('connections.editor.methodRetry', 'Retry')}
                        </Button>
                      </Show>
                    </div>
                  </Field>
                  <Show when={methodSettable() && hostModeChoice() === 'auto'}>
                    <p class="cm-hint">
                      {t(
                        'connections.editor.methodAutoHint',
                        "nocx chooses the integration method when you connect. It asks only if this machine has no recorded answer. If the machine has already allowed the helper, it continues to use it without asking again. Auto clears only the saved method, not the machine's permission.",
                      )}
                    </p>
                  </Show>
                  <Show when={hostModeChoice() === 'helper' && methodSettable()}>
                    <p class="cm-hint">
                      {t(
                        'connections.editor.helperHint',
                        'The helper is a binary nocx deploys on the destination. Permission to deploy it belongs to the machine, not to this connection: nocx asks the first time it connects, and every connection to that host reuses the answer.',
                      )}
                    </p>
                  </Show>
                  <Show when={methodChangeHint()}>{(hint) => <p class="cm-hint">{hint()}</p>}</Show>
                  <div class="cm-check-group">
                    <Checkbox
                      label={t('connections.editor.fieldAgentForward', 'Agent forward')}
                      checked={fvBool('agentForward')}
                      onChange={(v) => setOption('agentForward', v)}
                    />
                    <Checkbox
                      label={t(
                        'connections.editor.fieldCanBeJumpServer',
                        'Can be used as jump server',
                      )}
                      checked={fvBool('canBeJumpServer')}
                      onChange={(v) => setOption('canBeJumpServer', v)}
                    />
                  </div>
                </Stack>
              ),
            },
            {
              id: 'forwards',
              label: t('connections.editor.tabForwards', 'Forwards'),
              content: () => (
                <Stack>
                  <p class="cm-hint">
                    {t(
                      'connections.forward.hint',
                      'Forwards opened automatically when this connection comes up. A forward that fails — a busy local port, a refused acquire — fails its row only; the session and every other forward still establish.',
                    )}
                  </p>
                  <EditableRowList
                    rows={forwards()}
                    ariaLabel={t('connections.forward.storedAria', 'Stored forwards')}
                    addLabel={t('connections.forward.add', 'Add forward')}
                    emptyLabel={t(
                      'connections.forward.empty',
                      'No forwards — add one to open it automatically on connect.',
                    )}
                    removeLabel={(i) =>
                      `${t('connections.forward.removeHead', 'Remove forward')} ${i + 1}`
                    }
                    removeTitle={t('ui.rowList.remove', 'Remove')}
                    onRemove={removeForward}
                    onAdd={addForward}
                    renderRow={(row, i) => renderForwardRow(row, i)}
                    error={profileValidation.error('forwards')}
                  />
                </Stack>
              ),
            },
          ]}
          active={profileSection()}
          onChange={setProfileSection}
          ariaLabel={t('connections.editor.sectionsAria', 'Connection sections')}
        />

        {/* Pinned under the pane, like the group editor's blast radius: what a
            move does to inherited settings has to be in front of the person
            making it, not filed behind a section they can decline to open. */}
        <Show
          when={
            profileMoveImpact() &&
            ((profileMoveImpact()!.affectedProfiles?.length ?? 0) > 0 ||
              profileMoveImpact()!.dangerous)
          }
        >
          <div class="cm-group-impact">{renderImpactSummary(profileMoveImpact()!)}</div>
        </Show>
      </div>
    )
  }

  // ── Main render ────────────────────────────────────────────────────────

  return (
    <div class="cm-root">
      <CollectionView
        searchValue={searchQuery()}
        actionsLabel={t('ui.collection.actions', 'Collection actions')}
        onSearch={setSearchQuery}
        searchPlaceholder={t('connections.list.searchPlaceholder', 'Filter connections')}
        searchLabel={t('connections.list.searchPlaceholder', 'Filter connections')}
        actions={
          <>
            <Button variant="default" onClick={openImportDialog}>
              {t('connections.list.import', 'Import…')}
            </Button>
            <Button variant="default" onClick={startNewGroup}>
              {t('connections.list.newGroup', 'New group')}
            </Button>
            <Button variant="primary" onClick={startNewProfile}>
              {t('connections.list.newConnection', '+ New connection')}
            </Button>
          </>
        }
        hasItems={profiles().length > 0 || groups().length > 0}
        empty={
          <EmptyState
            title={t('connections.list.emptyTitle', 'No connections yet')}
            description={t(
              'connections.list.emptyDescription',
              'Add one by hand, or import from ~/.ssh/config, Tabby, or an export.',
            )}
            action={
              <>
                <Button variant="primary" onClick={startNewProfile}>
                  {t('connections.list.newConnection', '+ New connection')}
                </Button>
                <Button variant="default" onClick={openImportDialog}>
                  {t('connections.list.import', 'Import…')}
                </Button>
              </>
            }
          />
        }
        after={
          /* The remote footprint (nocx-mlm7 P10): hosts nocx has installed
             shell integration on, and the uninstall action for the ones a
             saved connection reaches. It travels INSIDE the list's scroller
             (nocx-rnz2j) — as a sibling it could not shrink, so flexbox
             collapsed the list to 0px and the toolbar landed on this
             section's heading. Placed here, never repainted. */
          <FootprintSection client={props.footprintClient} />
        }
      >
        <div role="list" aria-label={t('connections.list.ariaLabel', 'Connection list')}>
          <For each={tree()}>{(node) => renderGroupSection(node)}</For>
          <Show when={ungrouped().length > 0}>
            <div class="cm-group-header" role="heading" aria-level={2}>
              <Caption>
                {groups().length > 0
                  ? t('connections.list.ungrouped', 'Ungrouped')
                  : t('connections.list.connections', 'Connections')}
              </Caption>
              <span class="cm-group-count">{`(${ungrouped().length})`}</span>
            </div>
            <For each={ungrouped()}>{(p) => renderRow(p)}</For>
          </Show>
        </div>
        {/* A filter that matches nothing hid every row and every group and
              said nothing, which is indistinguishable from the list failing
              to load. */}
        <Show when={filterText() !== '' && filteredProfiles().length === 0}>
          <EmptyState
            title={t('connections.filter.emptyTitle', 'Nothing matches this filter')}
            description={`${t('connections.filter.emptyHead', "No connection's name, host or user contains")} "${filterText()}".`}
          />
        </Show>
      </CollectionView>

      {/* Editor Dialog */}
      <Show when={editing()}>
        {(profile) => (
          <Dialog
            open={dialogOpen()}
            closeAria={t('ui.dialog.closeAria', 'Close dialog')}
            closeTitle={t('ui.dialog.closeTitle', 'Close')}
            onClose={() => {
              const owner = opening
              if (owner) closeEditor(owner)
            }}
            title={
              profile().id
                ? `${t('connections.editor.title', 'Edit Connection:')} ${profile().name}`
                : t('connections.quick.title', 'New Connection')
            }
            size="lg"
            onSubmit={() => {
              const owner = opening
              if (owner) void saveProfile(owner, profile())
            }}
            footerStart={
              profile().id ? (
                <Button
                  variant="danger"
                  onClick={() => {
                    const owner = opening
                    if (owner) void deleteProfile(owner, profile())
                  }}
                >
                  {t('connections.editor.delete', 'Delete Connection')}
                </Button>
              ) : (
                <Checkbox
                  checked={addMore()}
                  label={t('connections.editor.addMore', 'Add more')}
                  onChange={(checked) => {
                    setAddMore(checked)
                  }}
                />
              )
            }
            footer={
              <>
                <Button
                  variant="default"
                  onClick={() => {
                    const owner = opening
                    if (owner) closeEditor(owner)
                  }}
                >
                  {t('connections.common.cancel', 'Cancel')}
                </Button>
                <Button
                  variant="primary"
                  onClick={() => {
                    const owner = opening
                    if (owner) void saveProfile(owner, profile())
                  }}
                >
                  {profile().id
                    ? t('connections.editor.save', 'Save Connection')
                    : t('connections.editor.create', 'Create Connection')}
                </Button>
              </>
            }
          >
            {renderProfileForm(profile)}
            {/* The password GENERATOR, reached from the field's panel rather
                than from a button beside it (nocx-3o0ed.4). The lock's plain
                "Add a secret…" row means "I want a new one here", and on a
                connection's password field a new one is a password — so that
                row opens this, and what it generates or the person types is
                minted and bound by the same call the store row uses. There is
                no "Set Password" action any more: a second control offering
                the same act beside a field that can do it is the vocabulary
                this epic removes. */}
            <PasswordEditor
              open={profilePasswordOpen()}
              value={profilePasswordValue()}
              prompt={`${t('connections.editor.passwordForHead', 'Password for')} ${
                editing()?.options.user ||
                editing()?.options.host ||
                t('connections.editor.connectionWord', 'connection')
              }`}
              onClose={() => {
                const owner = opening
                if (owner) closePasswordAsk(owner)
              }}
              onSave={(password) => {
                const owner = opening
                if (owner)
                  void mintProfilePassword(owner, password).then((entry) => {
                    closePasswordAsk(owner, entry)
                  })
              }}
            />
          </Dialog>
        )}
      </Show>

      {/* Quick-connect Dialog — creation starts from one field */}
      <Dialog
        open={quickConnectOpen()}
        closeAria={t('ui.dialog.closeAria', 'Close dialog')}
        closeTitle={t('ui.dialog.closeTitle', 'Close')}
        onClose={closeQuickConnect}
        title={t('connections.quick.title', 'New Connection')}
        size="lg"
        onSubmit={handleQuickConnect}
        footer={
          <>
            <Button variant="default" onClick={closeQuickConnect}>
              {t('connections.common.cancel', 'Cancel')}
            </Button>
            <Button variant="primary" onClick={handleQuickConnect}>
              {t('connections.quick.next', 'Next')}
            </Button>
          </>
        }
      >
        <TextField
          id="quick-connect-input"
          label={t('connections.quick.hostLabel', 'Host or connection string')}
          value={quickConnectValue()}
          onInput={(v) => setQuickConnectValue(v)}
          placeholder={t(
            'connections.quick.hostPlaceholder',
            'deploy@host:2222 or ssh://user@host:2222',
          )}
        />
        <p class="cm-hint">
          {t(
            'connections.quick.hint',
            'Paste a host, alias, or connection string above. Parsed fields will be filled into the form.',
          )}
        </p>
      </Dialog>

      {/* Import Dialog — bringing connections in from elsewhere */}
      <Dialog
        open={importOpen()}
        closeAria={t('ui.dialog.closeAria', 'Close dialog')}
        closeTitle={t('ui.dialog.closeTitle', 'Close')}
        onClose={closeImportDialog}
        dismissible={!importBusy() || importSource() === 'tabby'}
        title={t('connections.import.title', 'Import Connections')}
        size="lg"
        footer={
          <>
            <Button
              variant="default"
              disabled={importBusy() && importSource() !== 'tabby'}
              onClick={closeImportDialog}
            >
              {t('connections.common.cancel', 'Cancel')}
            </Button>
            <Button variant="primary" disabled={importBusy()} onClick={() => void runImport()}>
              {importBusy()
                ? t('connections.import.importing', 'Importing…')
                : importSource() === 'tabby'
                  ? t('connections.import.previewButton', 'Preview')
                  : t('connections.import.importButton', 'Import')}
            </Button>
          </>
        }
      >
        <Field for="cm-import-source" label={t('connections.import.sourceLabel', 'Source')}>
          <div class="cm-radio-group">
            <For each={IMPORT_SOURCES()}>
              {(src) => (
                <Radio
                  value={src.value}
                  checked={importSource() === src.value}
                  disabled={importBusy()}
                  onChange={(v) => {
                    setImportSource(v as ImportSource)
                    // A file chosen for one source is not a file for another.
                    setImportFile(null)
                  }}
                  name="cm-import-source"
                  label={src.label}
                />
              )}
            </For>
          </div>
        </Field>

        {/* The file row is always present, and disabled for the source that
            takes no file. Showing it conditionally made the dialog change
            height under the pointer as the user moved down the radio list —
            the buttons they were reaching for moved away from them. Keyed on
            the source so switching between the two file sources remounts the
            picker: FileInput holds the chosen name internally and would
            otherwise still display a file we have just discarded. */}
        <Show when={importSource()} keyed>
          {(src) => (
            <Field for="cm-import-file" label={t('connections.import.fileLabel', 'File')}>
              <FileInput
                id="cm-import-file"
                accept={src === 'tabby' ? '.yml,.yaml' : '.json'}
                disabled={importBusy() || src === 'sshConfig'}
                onChange={setImportFile}
              />
            </Field>
          )}
        </Show>

        {/* Passphrase field for encrypted Tabby vaults. */}
        <Show when={importSource() === 'tabby'}>
          <Field
            for="cm-import-passphrase"
            label={t('connections.import.passphraseLabel', 'Vault passphrase (if encrypted)')}
          >
            <TextField
              id="cm-import-passphrase"
              type="password"
              disabled={importBusy()}
              value={importPassphrase()}
              onInput={(v) => setImportPassphrase(v)}
              placeholder={t(
                'connections.import.passphrasePlaceholder',
                'Leave blank unless the Tabby vault is encrypted',
              )}
            />
          </Field>
        </Show>

        <p class="cm-hint cm-import-hint">{importHint()}</p>
      </Dialog>

      {/* Tabby Import Preview Dialog */}
      <Show when={previewOpen() && previewResult()}>
        {(preview) => (
          <Dialog
            open={previewOpen()}
            closeAria={t('ui.dialog.closeAria', 'Close dialog')}
            closeTitle={t('ui.dialog.closeTitle', 'Close')}
            onClose={closePreview}
            dismissible={!executeBusy()}
            title={t('connections.preview.title', 'Tabby Import Preview')}
            size="lg"
            footer={
              <>
                <Button variant="default" disabled={executeBusy()} onClick={closePreview}>
                  {t('connections.common.cancel', 'Cancel')}
                </Button>
                <Button
                  variant="primary"
                  disabled={executeBusy()}
                  onClick={() => void executeImport()}
                >
                  {executeBusy()
                    ? t('connections.import.importing', 'Importing…')
                    : t('connections.import.importButton', 'Import')}
                </Button>
              </>
            }
          >
            <Stack gap="default">
              <p>
                {t('connections.preview.summaryHead', 'The Tabby configuration contains')}{' '}
                <strong>{preview().profilesToImport}</strong>{' '}
                {preview().profilesToImport === 1
                  ? t('connections.preview.profileOne', 'profile')
                  : t('connections.preview.profileMany', 'profiles')}
                , <strong>{preview().groupsToImport}</strong>{' '}
                {preview().groupsToImport === 1
                  ? t('connections.preview.groupOne', 'group')
                  : t('connections.preview.groupMany', 'groups')}
                , {t('connections.preview.summaryAnd', 'and')}{' '}
                <strong>{preview().secretsToImport}</strong>{' '}
                {preview().secretsToImport === 1
                  ? t('connections.preview.secretOne', 'secret')
                  : t('connections.preview.secretMany', 'secrets')}
                .
              </p>

              <Show when={preview().warnings?.length}>
                <Section
                  title={t('connections.preview.warningsHeading', 'Review before importing')}
                >
                  <For each={preview().warnings}>
                    {(warning) => (
                      <StatusCard
                        tone="warning"
                        title={t('connections.preview.warningTitle', '{profile} — {field}', {
                          profile: warning.profile,
                          field: warning.field,
                        })}
                        description={tabbyWarningText(warning)}
                      />
                    )}
                  </For>
                </Section>
              </Show>

              <Show when={preview().profileEntries && preview().profileEntries!.length > 0}>
                <p>
                  <strong>{t('connections.preview.profilesHeading', 'Profiles')}</strong>
                </p>
                <For each={preview().profileEntries || []}>
                  {(entry) => (
                    <p>
                      {entry.name} —{' '}
                      {entry.action === 'new'
                        ? t('connections.preview.actionNew', 'new')
                        : entry.action === 'overwrite'
                          ? t('connections.preview.actionOverwrite', 'will overwrite existing')
                          : t('connections.preview.actionNeedsReview', 'needs review')}
                    </p>
                  )}
                </For>
              </Show>

              <Show when={preview().groupNames && preview().groupNames!.length > 0}>
                <p>
                  <strong>{t('connections.preview.groupsHeading', 'Groups')}</strong>
                </p>
                <For each={preview().groupNames || []}>{(name) => <p>{name}</p>}</For>
              </Show>

              <Show when={preview().secretEntries && preview().secretEntries!.length > 0}>
                <p>
                  <strong>{t('connections.preview.secretsHeading', 'Secrets')}</strong>
                </p>
                <For each={preview().secretEntries || []}>
                  {(entry) => (
                    <p>
                      {entry.name} (
                      {entry.type === 'passphrase'
                        ? t(
                            'connections.preview.passphraseUnbound',
                            'passphrase, saved separately in Vault for manual linking',
                          )
                        : t('connections.preview.password', 'password')}
                      )
                    </p>
                  )}
                </For>
              </Show>

              <Show when={preview().collisions && preview().collisions!.length > 0}>
                <p>
                  <strong>{t('connections.preview.collisionsHeading', 'Collisions')}</strong>
                </p>
                <For each={preview().collisions || []}>
                  {(c) => (
                    <p>
                      {c.kind} "{c.name}" —{' '}
                      {c.policy === 'overwrite'
                        ? t('connections.preview.policyOverwrite', 'will be overwritten')
                        : c.policy === 'refuse'
                          ? t('connections.preview.policyRefuse', 'import refused (already exists)')
                          : t('connections.preview.actionNeedsReview', 'needs review')}
                    </p>
                  )}
                </For>
              </Show>

              <Show when={preview().skippedSecrets && preview().skippedSecrets!.length > 0}>
                <p>
                  <strong>{t('connections.preview.skippedHeading', 'Skipped secrets')}</strong>
                </p>
                <For each={preview().skippedSecrets || []}>
                  {(s) => (
                    <p>
                      {s.secretType}: {tabbySkippedReason(s.reason)}
                    </p>
                  )}
                </For>
              </Show>

              <Show when={preview().secretsToImport > 0}>
                <p>
                  <strong>{t('connections.preview.destination', 'Destination:')}</strong>{' '}
                  {preview().secretProvider === 'system'
                    ? t('connections.preview.provider.system', 'OS keychain')
                    : preview().secretProvider === 'file'
                      ? t('connections.preview.provider.file', 'Encrypted file')
                      : t('connections.preview.provider.setup', 'Vault setup required')}
                </p>
              </Show>
            </Stack>
          </Dialog>
        )}
      </Show>

      {/* Group Editor Dialog */}
      <Show when={editingGroup()}>
        {(group) => (
          <Dialog
            open={groupDialogOpen()}
            closeAria={t('ui.dialog.closeAria', 'Close dialog')}
            closeTitle={t('ui.dialog.closeTitle', 'Close')}
            onClose={closeGroupEditor}
            // The live draft name, not the stored one: the title is where the
            // group's identity stays readable once the user is two sections
            // deep in defaults, and a title showing the old name while the
            // General field shows a new one is worse than no title at all.
            title={
              group().id
                ? `${t('connections.group.editTitle', 'Edit Group:')} ${groupDraft()?.name || group().name}`
                : groupDraft()?.name
                  ? `${t('connections.group.newTitleNamed', 'New Group:')} ${groupDraft()!.name}`
                  : t('connections.group.newTitle', 'New Group')
            }
            size="lg"
            onSubmit={() => void saveGroup()}
            footer={
              <>
                <Button variant="default" onClick={closeGroupEditor} disabled={groupApplyBusy()}>
                  {t('connections.common.cancel', 'Cancel')}
                </Button>
                <Button
                  variant={groupImpact()?.dangerous ? 'danger' : 'primary'}
                  disabled={groupApplyBusy() || (groupImpact()?.dangerous && !dangerConfirmed())}
                  onClick={() => void saveGroup()}
                >
                  {groupApplyBusy()
                    ? t('connections.group.applying', 'Applying…')
                    : group().id
                      ? t('connections.group.saveGroup', 'Save Group')
                      : t('connections.group.createGroup', 'Create Group')}
                </Button>
              </>
            }
          >
            {renderGroupEditor()}
          </Dialog>
        )}
      </Show>

      {/* Group Delete Confirmation Dialog */}
      <Show when={deleteConfirmOpen()}>
        <Dialog
          open={deleteConfirmOpen()}
          closeAria={t('ui.dialog.closeAria', 'Close dialog')}
          closeTitle={t('ui.dialog.closeTitle', 'Close')}
          onClose={cancelDeleteGroup}
          // Which group. A confirmation that does not name what it is about to
          // destroy is asking the user to remember which row they clicked.
          title={
            deleteGroupName()
              ? `${t('connections.delete.titleNamed', 'Delete Group:')} ${deleteGroupName()}`
              : t('connections.delete.title', 'Delete Group')
          }
          footer={
            <>
              {/* autofocus on Cancel, deliberately. A native showModal()
                  focuses the first focusable descendant, and this dialog's
                  body is text — so focus landed on "Delete Group" and one
                  Enter, pressed by someone who was still typing a moment ago,
                  destroyed the group. The safe action takes the focus and
                  comes first; the destructive one has to be aimed at. */}
              <Button
                variant="default"
                onClick={cancelDeleteGroup}
                disabled={deleteBusy()}
                autofocus
              >
                {t('connections.common.cancel', 'Cancel')}
              </Button>
              <Button
                variant="danger"
                disabled={deleteBusy() || deleteImpact()?.deleteImpact?.action === 'refuse'}
                onClick={() => void executeDeleteGroup()}
              >
                {deleteBusy()
                  ? t('connections.delete.deleting', 'Deleting…')
                  : deleteImpact()?.deleteImpact?.action === 'refuse'
                    ? t('connections.delete.cannotDelete', 'Cannot Delete')
                    : t('connections.delete.deleteGroupButton', 'Delete Group')}
              </Button>
            </>
          }
        >
          <Show when={deleteBusy() && !deleteImpact()}>
            <p>{t('connections.impact.computing', 'Computing impact…')}</p>
          </Show>
          <Show when={deleteImpact()?.deleteImpact} keyed>
            {(di) => (
              <div class="cm-delete-impact">
                <Show when={di.action === 'refuse'}>
                  <div class="cm-impact-danger-badge" role="alert">
                    {t('connections.delete.cannotDelete', 'Cannot Delete')}
                  </div>
                  {/* A refusal is the group having gone between opening this
                      dialog and the preview (`ws_groups.go` refuses a delete
                      impact only for an unknown group or a tree the removal
                      would break). Nothing the person can move is in the way,
                      so the sentence sends them to refresh, never to shuffle
                      connections inside a group that may not exist. */}
                  <p>
                    {t(
                      'connections.delete.refused',
                      'Could not delete this group. Refresh the list and try again.',
                    )}
                  </p>
                </Show>
                <Show when={di.action === 'promote_to_root'}>
                  {/* The question, in our words and with the group's own name
                      inside it. The `?` is drawn here rather than carried by
                      the sentence that follows, which used to leave a space
                      before it: "Delete the group Production ?"
                      (ALX-3739). */}
                  <p>
                    {t('connections.delete.promoteHead', 'Delete the group')}{' '}
                    <strong>{deleteGroupName()}</strong>
                    {'? '}
                    {t(
                      'connections.delete.promoteTail',
                      'Its connections and subgroups move to the top level; nothing is deleted with it.',
                    )}
                  </p>
                  <p class="cm-delete-reason">
                    {deleteImpactSentence(
                      di.affectedGroupIds?.length ?? 0,
                      deleteImpact()?.affectedProfiles?.length ?? 0,
                    )}
                  </p>
                  <Show
                    when={
                      deleteImpact()?.affectedProfiles &&
                      deleteImpact()!.affectedProfiles!.length > 0
                    }
                  >
                    <Section title={t('connections.impact.affectedTitle', 'Affected Connections')}>
                      {renderImpactSummary(deleteImpact()!)}
                    </Section>
                  </Show>
                </Show>
              </div>
            )}
          </Show>
        </Dialog>
      </Show>
      {/* Key-passphrase ask — raised when a saved key wants its passphrase.
          Rendered at the root so the top-sheet Prompt floats above the editor
          dialog it interrupts. */}
      <Show when={passphraseAsk()}>
        {(ask) => (
          <KeyPassphrasePrompt
            open
            keyName={ask().keyName}
            keyRow={ask().keyRow}
            passphraseName={ask().passphraseName}
            client={props.client}
            onResult={(outcome, row) => {
              const resolve = ask().resolve
              setPassphraseAsk(null)
              resolve(outcome === 'saved' ? { saved: true, row } : { saved: false })
            }}
          />
        )}
      </Show>
      {/* Host-key decision — the same consent surface open-time failures use.
          Unknown is routine; changed is dangerous and names both fingerprints. */}
      <Show when={pendingHostKey()} keyed>
        {(pending) => (
          <HostKeyDialog
            evidence={pending.evidence}
            helperAsk={null}
            busy={hostKeyBusy()}
            onAcceptHostKey={() => void acceptPendingHostKey()}
            onChooseMethod={() => {}}
            onTrustAndConnect={() => {}}
            onClose={() => setPendingHostKey(null)}
          />
        )}
      </Show>
    </div>
  )
}
