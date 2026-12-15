/**
 * Which saved connection a draft is about to duplicate — one derivation, three
 * callers (ALX-3576 §4, §5).
 *
 * The editor used to save a second profile on the same `user@host` with no
 * word said, and so did both pane actions ("Save as connection", "Open as
 * connection"), each calling `createProfile` on its own. Three surfaces asking
 * "is this already saved" in three places is how the answers start to differ;
 * this module is the one question they ask, over the facts each of them
 * already holds — the loaded profile list and the live `~/.ssh/config` alias
 * list that Quick Connect reads (never a second parser of that file).
 *
 * Plain module: no solid-js, no DOM, no client — importable from a node test.
 */
import type { SSHAliasEntry, SSHProfile } from './profiles'

/** The port a connection dials when the profile names none: the backend's own
 *  default, so `22` and "unset" are the same destination rather than two. */
const DEFAULT_PORT = 22

// profiles.create.params.schema.json bounds the name in Unicode code points.
const MAX_PROFILE_NAME_RUNES = 200

/**
 * The identity two saved connections share when they dial the same place —
 * `user@host:port`, normalized, or `''` when the draft has no host yet.
 *
 * This is the union of "same destination" and "same visual clone": every
 * caller compares this one string, so a case-different host and an explicit
 * `:22` can never be treated one way in the editor and another in the panes.
 * An empty user is not the same as a named one — the backend resolves them
 * differently — so it stays in the key, empty.
 */
export function connectionTargetKey(options: SSHProfile['options']): string {
  const host = (options.host ?? '').trim().toLowerCase()
  if (host === '') return ''
  const user = (options.user ?? '').trim().toLowerCase()
  const port = options.port !== undefined && options.port > 0 ? options.port : DEFAULT_PORT
  return `${user}@${host}:${port}`
}

/** The profile name, normalized the way a person reads two names as one. */
function nameKey(profile: SSHProfile): string {
  return (profile.name ?? '').trim().toLowerCase()
}

/** A saved profile already at this draft's destination, and the profile whose
 *  name the draft reuses. `cloneOf` is set only when both are the SAME
 *  profile: a full visual clone, the one case the editor refuses to save. */
export interface ConnectionCollisions {
  /** Another profile dials the same `user@host:port`. */
  readonly target?: SSHProfile
  /** Another profile already answers to this name. */
  readonly name?: SSHProfile
  /** A live `~/.ssh/config` alias this host names and no saved profile covers. */
  readonly alias?: SSHAliasEntry
  /** Same destination AND same name — refusing this one is the whole point. */
  readonly cloneOf?: SSHProfile
}

/**
 * Everything `draft` collides with among `profiles`, plus the live alias it
 * would shadow.
 *
 * The profile being edited is excluded by id, so opening a saved connection and
 * renaming it never reports itself. `aliases` is the list `sshConfig.aliases`
 * answered — pass `[]` where the caller has none (the panes never ask), and the
 * alias half simply says nothing.
 */
export function findConnectionCollisions(
  draft: SSHProfile,
  profiles: readonly SSHProfile[],
  aliases: readonly SSHAliasEntry[],
): ConnectionCollisions {
  const others = profiles.filter((p) => p.id !== draft.id || draft.id === '')

  const targetKey = connectionTargetKey(draft.options)
  const draftName = nameKey(draft)

  // A full clone is looked for FIRST, and it is what `target` and `name` name
  // when one exists. A destination may hold several legitimate profiles (the
  // same host with a different key or group), so taking the first profile at
  // that destination would report a collision with one person never meant and
  // hand `Open existing` the wrong record. The clone is the only profile that
  // is a collision in both halves at once.
  const canClone = targetKey !== '' && draftName !== ''
  const clone = canClone
    ? others.find((p) => connectionTargetKey(p.options) === targetKey && nameKey(p) === draftName)
    : undefined

  const target =
    clone ??
    (targetKey === ''
      ? undefined
      : others.find((p) => connectionTargetKey(p.options) === targetKey))
  const name =
    clone ?? (draftName === '' ? undefined : others.find((p) => nameKey(p) === draftName))

  const alias = targetKey === '' ? undefined : aliasShadowedBy(draft, profiles, aliases)

  return { target, name, alias, cloneOf: clone }
}

/**
 * The live alias whose name the draft's host reuses, when nothing saved covers
 * it yet. A saved profile on the alias — by name or by host — already decided
 * what that word means, so the alias is no longer a fact about the draft.
 */
function aliasShadowedBy(
  draft: SSHProfile,
  profiles: readonly SSHProfile[],
  aliases: readonly SSHAliasEntry[],
): SSHAliasEntry | undefined {
  const draftHost = (draft.options.host ?? '').trim().toLowerCase()
  const alias = aliases.find((a) => a.alias.trim().toLowerCase() === draftHost)
  if (!alias) return undefined
  // What `covered` means is the picker's own rule, not a second one: Quick
  // Connect suppresses every alias some saved profile already targets by HOST
  // (`quick-connect-assembly.ts`, aliasRows' coveredAliases). A profile that
  // merely shares the alias's NAME is somebody's label, not a route into it —
  // comparing a profile's name with its own host was the defect this line used
  // to be, and it reported an unrelated profile as covering the alias.
  const aliasName = alias.alias.trim().toLowerCase()
  const covered = profiles.some((p) => (p.options.host ?? '').trim().toLowerCase() === aliasName)
  return covered ? undefined : alias
}

/**
 * `base`, or the first free `base (N)` — what the Quick Connect dialog names a
 * new connection when the host typed there is already somebody's name, so the
 * second `macmini` arrives as `macmini (2)` instead of as a clone nobody can
 * tell apart in the list.
 */
export function uniqueProfileName(
  base: string,
  profiles: readonly SSHProfile[],
  { alwaysSuffix = false } = {},
): string {
  const taken = new Set(profiles.map(nameKey))
  const stem = [...base.trim()]
  const name = stem.slice(0, MAX_PROFILE_NAME_RUNES).join('').trimEnd()
  if (!alwaysSuffix && !taken.has(name.toLowerCase())) return name

  for (let n = 2; ; n++) {
    const suffix = ` (${n})`
    const prefix = stem
      .slice(0, MAX_PROFILE_NAME_RUNES - suffix.length)
      .join('')
      .trimEnd()
    const candidate = prefix + suffix
    if (!taken.has(candidate.toLowerCase())) return candidate
  }
}
