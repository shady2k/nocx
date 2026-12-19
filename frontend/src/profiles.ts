import { Dispatcher } from './dispatcher'
import type { ConnectionTestResult } from './generated/connections.probe'
import type { SettingsSet } from './generated/settings.set'
import type { TrustHostKeyResult } from './generated/connections.trustHostKey'
import type { ConnectionsSetIntegrationMethodResult } from './generated/connections.setIntegrationMethod'
import type { ConnectionsHostModeResult } from './generated/connections.hostMode'
import type { ConnectionsSetHostModeResult } from './generated/connections.setHostMode'
import type { HostMode } from './capability'
import type { SaveKeyMaterialMintResult } from './generated/secrets.saveKeyMaterial'
import type { BackupCreateResult } from './generated/backup.create'
import type { BackupRestorePreview as RestorePreview } from './generated/backup.preview'
import type { BackupRestoreResult as RestoreResult } from './generated/backup.restore'
import type { BackupSaveFileResult as SaveFileResult } from './generated/backup.saveToFile'
import type { SettingsDescribe } from './generated/settings.describe'
import type { TabbyImportResult } from './generated/profiles.tabbyExecute'
import type { TabbyPreviewResponse } from './generated/profiles.tabbyPreview'
import { t } from './i18n/locale-model'
import { basenameOf } from './ui/path-name'

export type { TabbyPreviewResponse } from './generated/profiles.tabbyPreview'

// Profile/group models + IPC client for the connection manager.
// Mirrors the backend internal/profile package (nocx-fxs.1) and the
// JSON-RPC control-plane methods wired in nocx-fxs.5.

// AuthMode controls which auth buckets are tried (null=Auto with full
// fallback-chain; a specific value restricts which buckets are attempted).
export type AuthMode = '' | 'password' | 'publicKey' | 'agent' | 'keyboardInteractive'

export interface BehaviorOnSessionEnd {
  value: 'auto' | 'keep' | 'reconnect' | 'close'
}

// Base holds the generic profile fields shared by all profile types.
export interface Base {
  id: string
  type: string
  name: string
  group?: string
  icon?: string
  color?: string
  disableDynamicTitle?: boolean
  behaviorOnSessionEnd?: 'auto' | 'keep' | 'reconnect' | 'close'
  weight?: number
  isBuiltin?: boolean
  isTemplate?: boolean
}

interface SSHProfileOptions {
  host: string
  port?: number
  // Secret bindings (ADR-0017 §1): the vault row handles this connection
  // authenticates with. The backend resolves them to stored references —
  // the renderer never holds or names a secret reference (ADR-0011 §2).
  passwordSecret?: string
  keySecret?: string
  keyPassphraseSecret?: string
  user?: string
  auth?: AuthMode
  // KeyPath is the file-based alternative to keySecret: the two are mutually
  // exclusive.
  keyPath?: string
  keepaliveInterval?: number
  readyTimeout?: number
  jumpHost?: string // Profile name or ID of the jump server
  jumpPort?: number // Jump server port
  jumpUser?: string // Jump server username
  jumpPassword?: string // Jump server password
  jumpAuthMode?: AuthMode // Jump server auth mode
  agentForward?: boolean
  /** Helper consent (unknown|granted|denied, spec §3.5). A persisted
   *  per-connection value that NO decision reads: consent to deploy the
   *  helper belongs to the machine, keyed by its host-key fingerprint
   *  (ADR-0034), and is answered at connect. The integration method is not it
   *  either (ADR-0105, nocx-1kejz.3) — and that has no per-connection field at
   *  all any more: it is the HOST's, read through `hostMode` (ADR-727g63tr
   *  decision 1). Kept on the wire until the field itself is removed; nothing
   *  in the renderer offers it any more. */
  helperConsent?: 'unknown' | 'granted' | 'denied'
  canBeJumpServer?: boolean // Whether this profile can be used as a jump server
  portDiscovery?: 'auto' | 'ask' | 'off'
  /** Stored forwards, opened when the connection comes up (spec §8, D5). */
  forwards?: ForwardSpec[]
}

/** The three forwarding strategies the tunnel model covers (spec D4). */
export type ForwardDirection = 'local' | 'remote' | 'dynamic'

/**
 * One stored forward on a connection profile (spec §8): topology and policy
 * only — never credentials. `bindHost` empty means 127.0.0.1 (the tunnel
 * layer's default); `bindPort` 0 means an ephemeral port the OS allocates;
 * `destination` is "host:port" for local/remote and absent for dynamic.
 */
export interface ForwardSpec {
  direction: ForwardDirection
  bindHost?: string
  bindPort?: number
  destination?: string
}

export interface SSHProfile extends Base {
  options: SSHProfileOptions
}

export interface ProfileGroup {
  id: string
  parentGroupId?: string
  name: string
  description?: string
  defaults?: Record<string, unknown>
  order?: number
  color?: string
  icon?: string
  /** Backend-owned: set on groups derived from ~/.ssh/config and Tabby imports. */
  editable?: boolean
}

// toProfileGroup projects a group down to the shape the group params contracts
// declare, and is the ONE place a group is prepared for the wire.
//
// Two kinds of extra key reach a draft. A TreeNode carries `children` for the
// sidebar, and the editor deep-clones the node the user clicked. And the
// editor's Description field writes `description`, which no group contract
// declares and no backend field stores (nocx-3vgbn).
//
// Neither is ignored on arrival: the group params schemas are
// `additionalProperties: false`, and groups.impact, groups.create and
// groups.update decode with DisallowUnknownFields, so an extra key is answered
// -32602. That is what made the impact preview fail for every existing group
// while saving appeared to work — groups.apply used a plain Unmarshal and
// silently dropped the same keys (nocx-a0pf3).
//
// The projection is explicit rather than a `children`-shaped omission so that
// the next display-only field added to ProfileGroup does not reach the wire by
// default.
export function toProfileGroup(group: ProfileGroup): ProfileGroup {
  const projected: ProfileGroup = { id: group.id, name: group.name }
  if (group.parentGroupId !== undefined) projected.parentGroupId = group.parentGroupId
  if (group.icon !== undefined) projected.icon = group.icon
  if (group.color !== undefined) projected.color = group.color
  if (group.defaults !== undefined) projected.defaults = group.defaults
  if (group.editable !== undefined) projected.editable = group.editable
  return projected
}

// TreeNode is a ProfileGroup with its children resolved — the output of
// buildGroupTree.
export interface TreeNode extends ProfileGroup {
  children: TreeNode[]
}

// buildGroupTree turns a flat group list into a nested tree via parentGroupId.
// Orphaned groups (parent not found) become roots.
export function buildGroupTree(groups: ProfileGroup[]): TreeNode[] {
  const map = new Map<string, TreeNode>()
  const roots: TreeNode[] = []

  for (const g of groups) {
    map.set(g.id, { ...g, children: [] })
  }

  for (const g of groups) {
    const node = map.get(g.id)!
    if (g.parentGroupId && map.has(g.parentGroupId)) {
      map.get(g.parentGroupId)!.children.push(node)
    } else {
      roots.push(node)
    }
  }

  return roots
}

// resolveGroupPath walks the parent chain returning breadcrumb names
// (root first, leaf last). Cycle-guarded at 32 levels.
export function resolveGroupPath(groups: ProfileGroup[], id: string): string[] {
  const map = new Map(groups.map((g) => [g.id, g]))
  const path: string[] = []
  let current: ProfileGroup | undefined = map.get(id)
  let guard = 0
  while (current && guard < 32) {
    path.unshift(current.name)
    current = current.parentGroupId ? map.get(current.parentGroupId) : undefined
    guard++
  }
  return path
}

// parseQuickConnect parses "ssh://user@host:port", "user@host:port", "user@host",
// "host", "[host]:port" into a sparse SSHProfile (quick-connect entry).
//
// A PORT IS ONLY WHAT THE PERSON WROTE (nocx-u0yy1). No suffix leaves `port`
// absent, and `:22` writes 22: the destination still gets an answer when nobody
// chose one (an ~/.ssh/config Port directive, or ssh's own 22), and 22 names
// something the person really typed. A parser that defaulted to 22 erased that
// difference and made the pane send a port nobody chose.
//
// A suffix that is not a decimal port in 1…65535 is NOT read as "no port" and
// not as 22 — that would connect somewhere the person did not name. It leaves
// `host` empty, which is the parse-failure branch every caller already has
// (connections.tsx's form and the palette's ad-hoc row both refuse it by name).
export function parseQuickConnect(query: string): SSHProfile {
  let user = ''
  let rest = query.trim()

  // Strip ssh:// prefix — accept "ssh://user@host:port" as well as "user@host:port"
  const SSH_SCHEME = 'ssh://'
  if (rest.slice(0, SSH_SCHEME.length).toLowerCase() === SSH_SCHEME) {
    rest = rest.slice(SSH_SCHEME.length)
  }

  // The account comes off BEFORE the host, so `user@[::1]:22` reaches the
  // bracketed IPv6 branch with the address intact rather than falling into the
  // hostname branch with its brackets still on.
  const atIdx = rest.lastIndexOf('@')
  if (atIdx !== -1) {
    user = rest.slice(0, atIdx)
    rest = rest.slice(atIdx + 1)
  }

  let host = rest
  let portText: string | undefined
  if (rest.startsWith('[')) {
    // IPv6: [::1]:port or [::1]
    const closeBracket = rest.indexOf(']')
    if (closeBracket === -1) {
      host = rest
    } else {
      host = rest.slice(1, closeBracket)
      if (rest[closeBracket + 1] === ':') portText = rest.slice(closeBracket + 2)
    }
  } else {
    const colonIdx = rest.lastIndexOf(':')
    if (colonIdx !== -1) {
      host = rest.slice(0, colonIdx)
      portText = rest.slice(colonIdx + 1)
    }
  }

  let port: number | undefined
  if (portText !== undefined) {
    port = parsePortText(portText)
    if (port === undefined) host = ''
  }

  const options: SSHProfileOptions = { host, user: user || undefined }
  if (port !== undefined) options.port = port
  return {
    id: '',
    type: 'ssh',
    name: host,
    options,
  }
}

/** parsePortText reads a Quick Connect port suffix: the WHOLE suffix must be
 *  decimal digits and name a TCP port. */
function parsePortText(text: string): number | undefined {
  if (!/^[0-9]+$/.test(text)) return undefined
  const port = Number(text)
  if (port < 1 || port > 65535) return undefined
  return port
}

/** Build a saved SSHProfile from an SSH config alias. The host is set to the
 *  alias itself (not the resolved hostName) so palette suppression compares
 *  alias-to-alias, and user/port are only included when the config provided
 *  them — absent means "not set" rather than "explicit default". */
export function adoptAliasProfile(
  alias: string,
  user: string | undefined,
  port: number | undefined,
): SSHProfile {
  // No id. The backend mints it (ws.go, profiles.create) and returns the
  // record; the renderer minting one is what nocx-uxs5.10 removed, and the
  // caller must use the id createProfile hands back.
  const profile: SSHProfile = {
    id: '',
    name: alias,
    type: 'ssh',
    options: { host: alias },
  }
  if (user) profile.options.user = user
  if (port) profile.options.port = port
  return profile
}

/** How a saved profile authenticates, in the closed vocabulary both surfaces
 *  that list a connection describe it with (ALX-3576 §1).
 *
 *  It is a DERIVATION of the profile's own facts — no surface keeps a second
 *  answer, and Quick Connect reads this one (AD-8). `detail` is the single
 *  fact that tells two profiles of one kind apart: the key file's name, never
 *  its path. */
export interface HostAuthDescription {
  readonly label: string
  readonly tone: 'info' | 'neutral'
  readonly detail?: string
}

/**
 * Describe how `profile` authenticates.
 *
 * The explicit mode answers first where it names a method with no binding of
 * its own: a profile told to use the agent does not become a key profile
 * because an old secret is still attached to it. `Auto` and `publicKey` both
 * fall back to the chain the backend resolves, and that chain's first answer
 * is whichever binding the profile carries.
 */
export function describeHostAuth(profile: SSHProfile): HostAuthDescription {
  const options = profile.options
  if (options.auth === 'agent') {
    return { label: t('connections.auth.agent', 'SSH agent'), tone: 'neutral' }
  }
  if (options.auth === 'keyboardInteractive') {
    return { label: t('connections.auth.interactive', 'Interactive'), tone: 'neutral' }
  }
  if (options.auth === 'password') {
    return options.passwordSecret
      ? { label: t('connections.auth.vaultPassword', 'Vault password'), tone: 'info' }
      : { label: t('connections.auth.password', 'Password'), tone: 'neutral' }
  }
  if (options.keySecret) {
    return { label: t('connections.auth.vaultKey', 'Vault key'), tone: 'info' }
  }
  // An explicit publicKey mode answers with the key it was told to use. A
  // password secret left on the profile from an earlier mode is not a fact
  // about this one: reporting it would name a method the connection does not
  // offer, and hide the key file that decides the row's identity.
  if (options.auth === 'publicKey') {
    return options.keyPath
      ? {
          label: t('connections.auth.keyFile', 'Key file'),
          tone: 'neutral',
          detail: basenameOf(options.keyPath),
        }
      : { label: t('connections.auth.auto', 'Auto'), tone: 'neutral' }
  }
  if (options.passwordSecret) {
    return { label: t('connections.auth.vaultPassword', 'Vault password'), tone: 'info' }
  }
  if (options.keyPath) {
    return {
      label: t('connections.auth.keyFile', 'Key file'),
      tone: 'neutral',
      detail: basenameOf(options.keyPath),
    }
  }
  return { label: t('connections.auth.auto', 'Auto'), tone: 'neutral' }
}

// ── Effective profile types (wire format from profiles.effective) ──────────

// EffectiveSourceKind is a closed enum — switch on this, never parse id/label.
export type EffectiveSourceKind = 'profile' | 'group' | 'sshConfig' | 'global' | 'default'
export interface FieldSourceDTO {
  kind: EffectiveSourceKind
  id: string
  label: string
}

// EffectiveFieldDTO is the per-field wire representation.
export interface EffectiveFieldDTO {
  value: unknown
  source: FieldSourceDTO
}

// EffectiveProfileDTO is the per-profile wire representation.
export interface EffectiveProfileDTO {
  id: string
  fields: Record<string, EffectiveFieldDTO>
}

// EffectiveBatchResponse is the response from profiles.effective.
export interface EffectiveBatchResponse {
  profiles: EffectiveProfileDTO[]
  errors?: { id: string; error: string }[]
}

// ── SSH config alias types (wave 7 — nocx-c2ym.3) ─────────────────────
//
// Returned by sshConfig.aliases — live aliases from ~/.ssh/config.

/** One SSH host alias from ~/.ssh/config. */
export interface SSHAliasEntry {
  /** The Host pattern as written by the user. This is the identity. */
  readonly alias: string
  /** Resolved HostName (may equal alias when config sets none). */
  readonly hostName: string
  /** Resolved User (omitted when config sets none). */
  readonly user?: string
  /** Resolved Port (omitted when config sets none). */
  readonly port?: number
}

/** Why the SSH config could not be read. */
export interface SSHAliasUnavailable {
  readonly reason: 'no-ssh-binary' | 'timeout' | 'parse-failure'
  readonly detail: string
}

/** Response from sshConfig.aliases. */
export interface SSHAliasResponse {
  readonly aliases: SSHAliasEntry[]
  /** null when the read succeeded. */
  readonly unavailable: SSHAliasUnavailable | null
}

/** Result from importing ~/.ssh/config aliases. */
export interface SSHConfigImportResult {
  readonly profilesImported: number
  readonly skipped: number
}

/** Where the machine's SSH config lives, as the backend computed it. */
export interface SSHConfigPathResult {
  readonly path: string
  /** False when no SSH config resolver is wired — importing would fail. */
  readonly available: boolean
}

// ── Group impact types (wave 6 — nocx-uxs5) ──────────────────────────
//
// Returned by groups.impact — computed on the backend so inheritance
// is correctly reflected. The frontend renders what the backend answers.

/** One field that would change for a profile under a proposed group change. */
export interface FieldDiff {
  field: string
  oldValue: unknown
  newValue: unknown
  dangerous: boolean
}

/** Effective-field diff for one profile. */
export interface ProfileImpact {
  profileId: string
  profileName: string
  diffs: FieldDiff[]
}

/** What happens to children when a group is deleted. */
export interface DeleteImpact {
  action: string // "promote_to_root" | "refuse"
  reason: string // human-readable explanation
  affectedGroupIds?: string[] // child groups that would be reparented
}

/** Response from groups.impact. */
export interface GroupImpactResponse {
  dangerous: boolean
  affectedProfiles?: ProfileImpact[]
  deleteImpact?: DeleteImpact
}
// PatchParams is the request for profiles.patch.
export interface PatchParams {
  id: string
  set?: Record<string, unknown>
  unset?: string[]
}

// ProfileClient is the JSON-RPC client for profile/group/secret CRUD.
// It speaks the control-plane methods wired in nocx-fxs.5 (AD-1).
// RPC dispatch is delegated to a shared Dispatcher so request-ID allocation
// and response correlation are owned in one place.
export class ProfileClient {
  constructor(private dispatcher: Dispatcher) {}

  private call<T>(method: string, params: unknown): Promise<T> {
    return this.dispatcher.call<T>(method, params)
  }

  listProfiles(): Promise<SSHProfile[]> {
    return this.call('profiles.list', {})
  }
  createProfile(p: SSHProfile): Promise<SSHProfile> {
    return this.call('profiles.create', p)
  }
  updateProfile(p: SSHProfile): Promise<SSHProfile> {
    return this.call('profiles.update', p)
  }
  deleteProfile(id: string): Promise<boolean> {
    return this.call('profiles.delete', { id })
  }

  listGroups(): Promise<ProfileGroup[]> {
    return this.call('groups.list', {})
  }
  createGroup(g: ProfileGroup): Promise<ProfileGroup> {
    return this.call('groups.create', toProfileGroup(g))
  }
  updateGroup(g: ProfileGroup): Promise<ProfileGroup> {
    return this.call('groups.update', toProfileGroup(g))
  }
  deleteGroup(id: string): Promise<boolean> {
    return this.call('groups.delete', { id })
  }

  /** groups.impact — preview the effect of a proposed group change or delete. */
  groupImpact(params: {
    group?: ProfileGroup
    deleteGroupId?: string
  }): Promise<GroupImpactResponse> {
    if (!params.group) return this.call('groups.impact', params)
    return this.call('groups.impact', { ...params, group: toProfileGroup(params.group) })
  }

  /** groups.apply — atomically apply one or more group changes. */
  groupApply(groups: ProfileGroup[]): Promise<ProfileGroup[]> {
    return this.call('groups.apply', groups.map(toProfileGroup))
  }

  /** profiles.moveImpact — preview the effect of moving profile(s) to a new group. */
  moveImpact(params: {
    profileIds: string[]
    targetGroupId: string
  }): Promise<GroupImpactResponse> {
    return this.call('profiles.moveImpact', params)
  }

  /** A draft has no prior options. Its move diff contains the resolved
   * defaults, including Vault row handles, before any overrides are applied. */
  async previewDefaults(targetGroupId: string): Promise<Record<string, unknown>> {
    const id = 'draft:ssh'
    const result = await this.moveImpact({ profileIds: [id], targetGroupId })
    const draft = result.affectedProfiles?.find((p) => p.profileId === id)
    if (!draft) throw new Error('Missing SSH draft preview')
    return Object.fromEntries(draft.diffs.map((d) => [d.field, d.newValue]))
  }

  tabbyPreview(configYAML: string, passphrase?: string): Promise<TabbyPreviewResponse> {
    const params: Record<string, string> = { config: configYAML }
    if (passphrase) params.passphrase = passphrase
    return this.call('profiles.tabbyPreview', params)
  }

  tabbyExecute(planToken: string): Promise<TabbyImportResult> {
    return this.call('profiles.tabbyExecute', { planToken })
  }

  // Credential CRUD is gone with the aggregate (ADR-0017): the editor binds
  // vault secrets directly, and nothing here talks to credentials.*.

  // ── Secret minting (ADR-0017 §1) ─────────────────────────────────────
  // Each method mints a secret into the vault and returns the row handle
  // the editor names; the profile's options carry that handle and the
  // backend resolves it. `name` is the generated display name the secret
  // owns (ADR-0016); optional, and the backend falls back to rendering.
  savePassword(password: string, name?: string): Promise<{ row: string }> {
    return this.call('secrets.savePassword', { password, name })
  }
  saveKeyMaterial(
    keyText: string,
    name?: string,
  ): Promise<{ row: string } & SaveKeyMaterialMintResult> {
    return this.call('secrets.saveKeyMaterial', { keyText, name })
  }
  saveKeyPassphrase(keyRow: string, passphrase: string, name?: string): Promise<{ row: string }> {
    return this.call('secrets.saveKeyPassphrase', { keyRow, passphrase, name })
  }
  /** secrets.usage — the profiles (by effective resolution) that use the
   *  secret behind a row handle. Names the connections a delete would break
   *  (ADR-0017: the count is the number of profiles whose effective secret
   *  is this one). */
  secretUsage(row: string): Promise<{ profiles: ProfileRef[] }> {
    return this.call('secrets.usage', { row })
  }

  /** sessions.status — live + last-used state for a batch of profile IDs. */
  sessionStatus(profileIds: string[]): Promise<{ statuses: Record<string, SessionStatus> }> {
    return this.call('sessions.status', { profileIds })
  }

  /** connections.test — probe one profile, return typed outcome. */
  connectionTest(profileId: string): Promise<ConnectionTestResult> {
    return this.call('connections.test', { profileId })
  }

  /**
   * connections.trustHostKey — record the offered host key under the exact
   * backend-issued known_hosts identity. knownHostsHost and key are echoed
   * verbatim from hostKey evidence; the renderer never derives route identity.
   */
  trustHostKey(knownHostsHost: string, key: string): Promise<TrustHostKeyResult> {
    return this.call('connections.trustHostKey', { host: knownHostsHost, key })
  }

  /**
   * connections.setIntegrationMethod — record the person's answer to the
   * connect-time ask (ADR-0069): a choice of integration method, not a
   * yes/no about the helper. fingerprint is echoed verbatim from the open
   * failure's helperConsentData, and the answer is written to the HOST record
   * under it (ADR-727g63tr decision 1) — a saved connection has no copy.
   * host travels for the backend's log line only. Choosing helper also grants
   * the machine's consent by fingerprint (ADR-0034); raw and script write
   * nothing to that store.
   */
  setIntegrationMethod(
    fingerprint: string,
    method: 'raw' | 'script' | 'helper',
    host?: string,
  ): Promise<ConnectionsSetIntegrationMethodResult> {
    return this.call('connections.setIntegrationMethod', { fingerprint, method, host })
  }

  /** The integration method a saved connection's HOST keeps, in the closed set
   *  the host record carries (ADR-727g63tr decision 1). `auto` is not an
   *  answer but the absence of one: the connect-time ask decides, and for a
   *  destination known_hosts holds no key for it is the only value there is.
   *  The backend resolves the connection's destination — alias, port, jump
   *  route — exactly as an open would, because the record is keyed by the
   *  host-key fingerprint that resolution produces. */
  hostMode(profileId: string): Promise<ConnectionsHostModeResult> {
    return this.call('connections.hostMode', { profileId })
  }

  /** Set the integration method for the connection's HOST. `auto` forgets the
   *  record so the next open asks again. Choosing helper here records the
   *  METHOD only: permission to deploy the binary is the machine's and is
   *  asked at connect (ADR-0105). A record that could not be persisted is an
   *  RPC error whose message is the reason the editor puts after "Not saved: "
   *  — nothing about the host changes, so the same Save can be pressed again. */
  setHostMode(profileId: string, mode: HostMode): Promise<ConnectionsSetHostModeResult> {
    return this.call('connections.setHostMode', { profileId, mode })
  }

  /**
   * connections.passwordResolved — answer a backend-raised connection-
   * password prompt (connections.passwordRequest). outcome 'submitted'
   * carries the typed password and whether the user asked to remember it;
   * 'cancelled' dismisses the ask. The backend decides where and whether
   * the password is stored — this call only reports the decision.
   */
  passwordResolved(params: {
    requestId: string
    outcome: 'submitted' | 'cancelled'
    password?: string
    remember?: boolean
    /** What the answer is for (ADR-zb1e12cx): absent is the old wire, which
     *  carried passwords only. A `passphrase` answer names the key it opens;
     *  `remember` has no meaning for it. */
    kind?: 'password' | 'passphrase'
    key?: string
  }): Promise<Record<string, never>> {
    return this.call('connections.passwordResolved', params)
  }

  // with per-field provenance. Batch: pass several IDs in one call.
  loadEffective(ids: string[]): Promise<EffectiveBatchResponse> {
    return this.call('profiles.effective', { ids })
  }

  // patchProfile applies atomic set/unset operations to a profile and returns
  // its new effective entry. Use set for overrides, unset to revert to inherited.
  patchProfile(params: PatchParams): Promise<EffectiveProfileDTO> {
    return this.call('profiles.patch', params)
  }

  // ── SSH config aliases (wave 7 — nocx-c2ym.3) ─────────────────────

  /** List SSH host aliases from the machine's SSH config with resolved values. */
  listSSHAliases(): Promise<SSHAliasResponse> {
    return this.call('sshConfig.aliases', {})
  }

  /**
   * Which file listSSHAliases reads, and whether it can be read at all.
   *
   * Cheap by construction — no stat, no `ssh -G` — so a surface may ask merely
   * to name the file in its own text instead of assuming "~/.ssh/config".
   */
  sshConfigPath(): Promise<SSHConfigPathResult> {
    return this.call('sshConfig.path', {})
  }

  /**
   * Import ~/.ssh/config aliases as detached (non-live) nocx profiles.
   * Skips aliases whose name or host already exists among saved profiles.
   * Collision check is frontend-side, so concurrent edits may race — the
   * returned count is best-effort rather than exact.
   */
  async importSSHConfig(): Promise<SSHConfigImportResult> {
    const [aliasResp, existing] = await Promise.all([this.listSSHAliases(), this.listProfiles()])

    if (aliasResp.unavailable) {
      throw new Error(aliasResp.unavailable.detail)
    }

    // Build collision sets from existing profiles.
    const existingNames = new Set(existing.map((p) => p.name))
    const existingHosts = new Set(existing.map((p) => p.options.host))

    // Track seen-in-batch names and hosts for same-source dedup.
    const seenNames = new Set<string>()
    const seenHosts = new Set<string>()

    let imported = 0
    let skipped = 0

    for (const entry of aliasResp.aliases) {
      // Skip by name collision.
      if (existingNames.has(entry.alias) || seenNames.has(entry.alias)) {
        skipped++
        continue
      }
      // Skip by host collision.
      if (existingHosts.has(entry.hostName) || seenHosts.has(entry.hostName)) {
        skipped++
        continue
      }

      seenNames.add(entry.alias)
      seenHosts.add(entry.hostName)

      // No id: the backend mints it on profiles.create and returns the record.
      // Minting one here is what nocx-uxs5.10 removed.
      const p: SSHProfile = {
        id: '',
        type: 'ssh',
        name: entry.alias,
        options: {
          host: entry.hostName,
          ...(entry.user !== undefined ? { user: entry.user } : {}),
          ...(entry.port !== undefined ? { port: entry.port } : {}),
        },
      }

      try {
        await this.createProfile(p)
        imported++
      } catch (e) {
        // Race: profile created between our list and the create call.
        // Only count profile-exists errors as collisions; propagate all others.
        if (String(e).includes('profile already exists')) {
          skipped++
        } else {
          throw e
        }
      }
    }

    return { profilesImported: imported, skipped }
  }
  // Settings RPC (nocx-9m5 / STORE-5b).  No secret value ever appears in a
  // response — secrets go through secretSet/secretDelete/secretExists only.
  describeSettings(): Promise<SettingsDescribe> {
    return this.call('settings.describe', {})
  }
  getSnapshot(): Promise<{
    values: Record<string, unknown>
    overridden: string[]
    revision: number
  }> {
    return this.call('settings.getSnapshot', {})
  }
  setSetting(key: string, value: unknown): Promise<SettingsSet> {
    return this.call('settings.set', { key, value })
  }
  resetSetting(key: string): Promise<{ ok: true }> {
    return this.call('settings.reset', { key })
  }
  secretSet(key: string, value: string): Promise<{ ok: true }> {
    return this.call('settings.secretSet', { key, value })
  }
  secretDelete(key: string): Promise<{ ok: true }> {
    return this.call('settings.secretDelete', { key })
  }
  secretExists(key: string): Promise<{ exists: boolean }> {
    return this.call('settings.secretExists', { key })
  }
  // ── Backup & Restore RPC methods ─────────────────────────────────────

  async createBackup(): Promise<BackupCreateResult> {
    return this.call('backup.create', {})
  }

  async previewBackupRestore(contents: string, strategy: RestoreStrategy): Promise<RestorePreview> {
    return this.call('backup.preview', { contents, strategy })
  }

  async restoreBackup(
    contents: string,
    strategy: RestoreStrategy,
    previewToken: string,
  ): Promise<RestoreResult> {
    return this.call('backup.restore', { contents, strategy, previewToken })
  }

  async saveBackupToFile(fileName: string, contents: string): Promise<SaveFileResult> {
    return this.call('backup.saveToFile', { fileName, contents })
  }
}

// ── Secret usage types ──────────────────────────────────────────────────
//
// Returned by secrets.usage — resolved on the backend so inheritance is
// correctly reflected (a secret used through a group default is still "in
// use", and the frontend should not attempt to compute it).
export interface ProfileRef {
  profileId: string
  profileName: string
  source: 'profile' | 'group' | 'global' // 'group' and 'global' = inherited
  groupId?: string
  groupName?: string
}

/**
 * Closed-enum outcome from connections.test. Derived from the generated
 * ConnectionTestResult so the renderer's union and the wire enum cannot
 * drift apart.
 */
export type ProbeOutcome = ConnectionTestResult['outcome']

export type { ConnectionTestResult }

/** Session state for one profile ID from sessions.status. */
export interface SessionStatus {
  live: boolean
  lastUsed?: string
}

export type RestoreStrategy = RestorePreview['strategy']
export type { BackupCreateResult, RestorePreview, RestoreResult, SaveFileResult }
