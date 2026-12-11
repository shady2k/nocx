/**
 * The quick-connect host assembly — the single derivation of "which hosts do
 * I know", shared by the picker (quick-connect.tsx) and completion
 * (suggest/host-provider.ts). Plain module: no solid-js, no DOM, importable
 * from a node test.
 *
 * One derivation, two consumers (bead nocx-n9i6): completion routes the
 * picker's assembly read-only instead of rebuilding it, so the two can never
 * drift. This module is that assembly, lifted out of the UI module whose
 * solid-js/web import chain made it DOM-bound. The consumers fetch the raw
 * data themselves (each keeps its own RPC pattern) and turn the rows into
 * their own items — the picker adds the run callback, completion reads
 * label/id directly.
 *
 * The answer is typed rows plus the degraded-resolver condition as data —
 * never a human-facing label that would have to be parsed back out.
 */
import {
  describeHostAuth,
  resolveGroupPath,
  type ProfileGroup,
  type SSHAliasEntry,
  type SSHAliasUnavailable,
  type SSHProfile,
} from './profiles'
import { t } from './i18n/locale-model'

/** A saved profile that can be connected to (host filled in), as both
 *  surfaces list it. */
export interface HostProfileRow {
  /** The profile id — the stable identity completion dedups on. */
  readonly id: string
  /** What `ssh` takes: `user@host` when the profile has a user, else `host`.
   *  Completion inserts this verbatim, so it never carries a port — a port is
   *  `ssh -p 2222 host`, and `ssh host:2222` is a path, not a destination. */
  readonly label: string
  /** What the picker shows as the row's primary text: the same address with
   *  the port the profile names, when it names a non-default one (ALX-3577 §2).
   *  The picker activates a row by its id, never by parsing this text. */
  readonly displayLabel: string
  /** The profile's display name — what the tab and the composer call the
   *  connection, and what the forward drill lists. */
  readonly detail: string
  /** The row's second line: the facts that tell two profiles on one address
   *  apart, never the address again. See `profileSubtitle`. */
  readonly subtitle?: string
  /** How this connection signs in — the ONE description of it
   *  (`profiles.describeHostAuth`, ALX-3576 §2). Never a second branch over
   *  `keySecret`/`passwordSecret`/`keyPath`/`auth` here (AD-8). */
  readonly method: string
  /** The address opening the row acts on. */
  readonly host: string
  readonly user?: string
  /** The profile's port, when it names one. Carried because the pane a row
   *  opens STORES where it applies, and a row that dropped the port stored
   *  `:22` for every profile (nocx-xhm9e). The backend supplies the port
   *  when the person leaves it unset. */
  readonly port?: number
}

/** What an SSH-config alias row knows about its destination from the list it
 *  was read from: a SNAPSHOT, never an override for the open.
 *
 *  The alias is what is opened, and the backend resolves it itself — a second
 *  value sent as an override would put the config as it stood at list time
 *  ahead of the config as it stands now, which is the stale-override defect
 *  nocx-u0yy1 exists to end. These two values survive only for the existing
 *  "Save as connection" action, which must write a saved profile that keeps
 *  dialling where the alias did. */
export interface AliasSnapshot {
  readonly user?: string
  readonly port?: number
}

/** A live ~/.ssh/config alias after the saved-profile dedup, as both
 *  surfaces list it. Named by nothing outside this module: the rows reach the
 *  picker and completion through `aliasRows`'s own return type. */
interface HostAliasRow {
  /** `__ssh_alias:<alias>` — the stable identity completion dedups on. */
  readonly id: string
  /** `user@alias` when the alias has a user, else `alias` — what `ssh` takes,
   *  so completion's insert text and this label are the same string. */
  readonly label: string
  /** The row's primary text in the picker: `label` plus the port the config
   *  names, when it names a non-default one (ALX-3577 §2). */
  readonly displayLabel: string
  /** The resolved HostName when it differs from the alias. */
  readonly detail?: string
  /** The alias and its overrides — what opening the row acts on. */
  readonly alias: string
  readonly user?: string
  readonly port?: number
}

/** The alias half's answer: the deduped live rows, and why the resolver
 *  could not answer when it could not — typed data, never a label. */
export interface HostAliasAssembly {
  readonly aliases: HostAliasRow[]
  readonly degraded: SSHAliasUnavailable | null
}

/** A port only when the profile NAMES one: 0 and undefined defer to the
 *  backend, and `:22` is spelled by nobody. */
function namedPort(port: number | undefined): number | undefined {
  return port !== undefined && port > 0 && port !== 22 ? port : undefined
}

/** The dialable address — what `ssh` takes. */
function address(user: string | undefined, host: string): string {
  return user ? `${user}@${host}` : host
}

/** The same address with the port a person reads, for rows that show it. */
function displayAddress(user: string | undefined, host: string, port: number | undefined): string {
  const base = address(user, host)
  const named = namedPort(port)
  return named === undefined ? base : `${base}:${named}`
}

/**
 * The row's second line: what makes this profile different from the one under
 * it. It never repeats the address — that is the defect the owner's screenshot
 * showed (`shady@macmini   macmini`) — so the name arrives only when it says
 * something the address does not.
 *
 * Two profiles whose labels collide are the hard case: the method column is
 * the same for both, so the key file's own name is what tells them apart, and
 * only then is it added.
 */
function profileSubtitle(
  p: SSHProfile,
  label: string,
  groups: readonly ProfileGroup[],
  profiles: readonly SSHProfile[],
  duplicated: boolean,
): string | undefined {
  const host = p.options.host ?? ''
  const parts: string[] = []
  if (p.name !== host && p.name !== label) parts.push(p.name)
  if (duplicated) {
    // `describeHostAuth().detail` is the key file's name and nothing else, so
    // a collision of two Key file profiles is named by the file that differs.
    const key = describeHostAuth(p).detail
    if (key !== undefined) parts.push(key)
  }
  const group = p.group ? resolveGroupPath([...groups], p.group).join(' / ') : ''
  if (group !== '') parts.push(group)
  const jump = jumpHostName(p, profiles)
  if (jump !== undefined) parts.push(`${t('quickConnect.row.via', 'via')} ${jump}`)
  return parts.length > 0 ? parts.join(' · ') : undefined
}

/**
 * The name a jump server is known by. A profile may name it by id or by name
 * (the field accepts both); the row says the name, and an unresolved value is
 * shown as it was typed rather than dropped.
 */
function jumpHostName(p: SSHProfile, profiles: readonly SSHProfile[]): string | undefined {
  const jump = p.options.jumpHost
  if (!jump) return undefined
  const target = profiles.find((x) => x.id === jump) ?? profiles.find((x) => x.name === jump)
  return target?.name ?? jump
}

/**
 * The saved-profile half of the host list. A profile saved before its host
 * was filled in is not a connection: opening it hands the backend an empty
 * address and the tab comes up on "Terminal failed to start"; it would also
 * render as a row with an empty primary label — a stray indent rather than a
 * line. The palette lists what can be connected to; finishing such a profile
 * is what the New-connection action is for.
 */
export function profileRows(
  profiles: SSHProfile[],
  groups: readonly ProfileGroup[] = [],
): HostProfileRow[] {
  const connectable = profiles.filter((p) => p.options.host != null && p.options.host.trim() !== '')
  // A label two rows share cannot tell them apart, so those rows are the ones
  // that go looking for another fact (the key file's name).
  const labels = new Map<string, number>()
  for (const p of connectable) {
    const label = address(p.options.user, p.options.host ?? '')
    labels.set(label, (labels.get(label) ?? 0) + 1)
  }
  return connectable.map((p) => {
    const user = p.options.user
    const host = p.options.host ?? ''
    const label = address(user, host)
    // Both 0 and undefined defer to the backend for the port.
    const port = p.options.port !== undefined && p.options.port > 0 ? p.options.port : undefined
    return {
      id: p.id,
      label,
      displayLabel: displayAddress(user, host, port),
      detail: p.name,
      subtitle: profileSubtitle(p, label, groups, connectable, (labels.get(label) ?? 0) > 1),
      method: describeHostAuth(p).label,
      host,
      user,
      port,
    }
  })
}

/**
 * The live half of the host list: ~/.ssh/config aliases, deduped against the
 * saved profiles (an alias already targeted by a saved profile is suppressed
 * — the profile is ours and wins), plus the degraded-resolver condition as
 * typed data. When the resolver could not answer, no aliases are offered and
 * the condition is carried in `degraded` — the surfaces decide how to say so.
 */
export function aliasRows(input: {
  profiles: SSHProfile[]
  aliases: SSHAliasEntry[]
  unavailable: SSHAliasUnavailable | null
}): HostAliasAssembly {
  if (input.unavailable != null) {
    return { aliases: [], degraded: input.unavailable }
  }
  // Get saved profiles for deduplication: an alias already targeted by a
  // saved profile is suppressed (priority is ours).
  const coveredAliases = new Set(
    input.profiles
      .filter((p) => p.options.host != null && p.options.host.trim() !== '')
      .map((p) => p.options.host),
  )
  return {
    aliases: input.aliases
      .filter((a) => !coveredAliases.has(a.alias))
      .map((a) => ({
        id: `__ssh_alias:${a.alias}`,
        label: address(a.user, a.alias),
        displayLabel: displayAddress(a.user, a.alias, a.port),
        detail: a.hostName !== a.alias ? a.hostName : undefined,
        alias: a.alias,
        user: a.user,
        port: a.port,
      })),
    degraded: null,
  }
}
