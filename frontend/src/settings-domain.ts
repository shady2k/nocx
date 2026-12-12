/**
 * settings-domain — framework‑neutral settings domain transitions.
 *
 * Three pieces of domain logic extracted from settings.ts:
 *   1. Draft preservation on rejected save.
 *   2. Provenance‑based reset.
 *   3. Snapshot revision policy (AD-7 model: authority encoded in the type).
 *
 * No DOM dependency, no Solid import. Pure functions and branded types only.
 *
 * AD-7 model: AcceptedSnapshot can ONLY be produced by
 * AcceptedSnapshot.accept(), which performs the revision check.  No code path
 * can create an "accepted" snapshot without going through the gate — the
 * private constructor enforces it at compile time.
 */

// ── Types ──────────────────────────────────────────────────────────────────

import type { Declaration } from './generated/settings.describe'

/**
 * The settings wire vocabulary, generated from contracts/settings.describe.schema.json
 * (npm run contracts) — never hand-edited. The domain re-exports it so
 * callers keep importing from here; a hand-written type can want a field the
 * wire does not carry, a generated one cannot (contracts/README.md).
 */
export type { Declaration, SettingsGroup } from './generated/settings.describe'

/**
 * The catalogue lookups, handed in by the surface that renders.
 *
 * This module stays framework-neutral (no Solid import, no signal), so it
 * cannot read `t()`/`tPlural()` itself; the surface passes both, and their
 * signatures fit these two fields exactly. The default answers the declared
 * English, which is what a unit or a sentence falls back to when the catalogue
 * has no entry.
 *
 * `count` exists because a unit is a WORD and Russian declines it by the
 * number it follows: one declension per range ("1 – 240 минут") is wrong the
 * moment a field holds `1` ("1 минут") or a minimum of one is refused
 * ("Не меньше 1 минут") — review of ALX-3756 §3, and the reason the unit is
 * resolved with the number in hand rather than once per declaration.
 */
export interface Copy {
  /** One finished string: the catalogue's, or the English the caller passed. */
  text(key: string, english: string, params?: Record<string, string | number>): string
  /** One count-dependent word: the catalogue's plural forms, or the English
   *  the caller passed (which carries its own number where it needs one). */
  count(key: string, count: number, english: string): string
}

const ENGLISH: Copy = {
  text: (_key, english) => english,
  count: (_key, _count, english) => english,
}

/**
 * The unit a declaration names, for a particular number, in the active
 * locale.
 *
 * `Declaration.unit` is TYPED DATA from the backend ("days", "minutes",
 * "characters"), and the words a person reads are the catalogue's. The unit
 * used to be printed verbatim, which put an English word at the end of every
 * range on a Russian Settings page — "≥ 0 дней"'s predecessor read "≥ 0
 * days", "1 – 240 minutes", "0 / 2000 characters" (ALX-3739).
 *
 * `count` is the number the unit stands beside, and it is what picks the
 * Russian form: the field's own value, or the bound the caption states. A unit
 * with no catalogue entry renders as declared, so a unit added on the backend
 * shows up instead of vanishing.
 */
export function unitLabel(
  unit: string | undefined,
  count: number,
  copy: Copy = ENGLISH,
): string | undefined {
  if (unit === undefined) return undefined
  return copy.count(`settings.unit.${unit}`, count, unit)
}

/** ` 12 days`, or nothing at all when the declaration names no unit. */
function unitSuffix(decl: Declaration, count: number, copy: Copy): string {
  const label = unitLabel(decl.unit, count, copy)
  return label === undefined ? '' : ' ' + label
}

/**
 * The permanent caption under a number field, read from the declaration —
 * never a literal the screen invents.
 *
 * It says what the CURRENT value means before it says what values are
 * allowed: at a sentinel the range is the less useful of the two, and a
 * field reading "0" above "0 – 3650 days" tells a user nothing about what
 * zero does. Away from the sentinel the range comes back.
 *
 * `copy` is the surface's catalogue lookup: the sentinel sentence is resolved
 * through its own minted key and the unit through [unitLabel], so the caption
 * is in the language the rest of the row is (ALX-3739). A range states one
 * unit for two numbers, so it takes the form of the bound that ends it — the
 * maximum when there is one, else the minimum.
 */
export function numberRangeCaption(
  decl: Declaration,
  value?: number,
  copy: Copy = ENGLISH,
): string | undefined {
  if (value === 0 && decl.zeroLabel !== undefined) {
    return decl.zeroLabelKey === undefined
      ? decl.zeroLabel
      : copy.text(decl.zeroLabelKey, decl.zeroLabel)
  }
  const suffix = unitSuffix(decl, decl.max ?? decl.min ?? 0, copy)
  if (decl.min !== undefined && decl.max !== undefined) {
    return `${decl.min} – ${decl.max}${suffix}`
  }
  if (decl.min !== undefined) return `≥ ${decl.min}${suffix}`
  if (decl.max !== undefined) return `≤ ${decl.max}${suffix}`
  return undefined
}

/** The out-of-range error for a numeric value, derived from the declaration's
 *  Min/Max. Returns undefined when the value is inside the bounds. The words
 *  are the catalogue's, so a refusal is in the same language as the field it
 *  sits under (ALX-3739). */
export function numberRangeError(
  decl: Declaration,
  value: number,
  copy: Copy = ENGLISH,
): string | undefined {
  if (decl.min !== undefined && value < decl.min) {
    return boundSentence(decl, decl.min, 'settings.range.atLeast', 'Must be at least', copy)
  }
  if (decl.max !== undefined && value > decl.max) {
    return boundSentence(decl, decl.max, 'settings.range.atMost', 'Must be at most', copy)
  }
  return undefined
}

/**
 * One bound sentence — `Must be at least 3650 days`, `Минимум: 1 минута`.
 *
 * The unit is resolved WITH the bound, so a minimum of one declines (`1
 * минута`, not `1 минут`): the number inside the sentence and the number beside
 * the field are the same number and may not disagree about its form. The
 * catalogue's Russian says `Минимум: …` rather than `Не меньше …` because the
 * nominative the unit takes beside a number is the form a colon introduces,
 * while `не меньше` would demand a genitive singular the field never shows.
 */
function boundSentence(
  decl: Declaration,
  bound: number,
  key: string,
  englishHead: string,
  copy: Copy,
): string {
  const value = `${bound}${unitSuffix(decl, bound, copy)}`
  return copy.text(key, `${englishHead} ${value}`, { value })
}

/**
 * How many characters a value is, counted the way the backend counts them:
 * runes, not UTF-16 code units. `"🙂".length` is 2 in JavaScript and 1 in
 * Go, and a bound whose two ends count differently is a bound the screen
 * states wrongly — it would refuse text the caption said was inside the
 * limit, or the other way round.
 */
function textLength(value: string): number {
  return [...value].length
}

/**
 * The permanent caption under a bounded text field: how long the text is
 * now, and how long it may be. Both halves, always — the criterion is that
 * the bound is STATED rather than enforced silently, and a limit that only
 * appears once you have crossed it is one you discover by losing text to it.
 *
 * Undefined for a text setting that declares no bound, which is every other
 * one today.
 */
export function textLengthCaption(
  decl: Declaration,
  value: string,
  copy: Copy = ENGLISH,
): string | undefined {
  if (decl.max === undefined) return undefined
  const suffix = unitSuffix(decl, decl.max, copy)
  return `${textLength(value)} / ${decl.max}${suffix}`
}

/**
 * The over-length error, in the same words numberRangeError uses for a
 * ceiling — one vocabulary for one kind of refusal. The field keeps showing
 * what the person typed: it is refused, never shortened behind them.
 */
export function textLengthError(
  decl: Declaration,
  value: string,
  copy: Copy = ENGLISH,
): string | undefined {
  if (decl.max === undefined || textLength(value) <= decl.max) return undefined
  return boundSentence(decl, decl.max, 'settings.range.atMost', 'Must be at most', copy)
}

/**
 * The save error a field should show BENEATH itself — undefined when the
 * field's own caption slot already carries the same fact.
 *
 * Both layers legitimately reject an out-of-range number: the screen from
 * the declaration's Min/Max, and the backend because it is the authority and
 * must never take the value on the screen's word. Rendering both puts the
 * fact on screen twice, the second time in the backend's language — measured
 * in a real browser on 2026-08-01: a caption reading "Must be at least 128
 * MiB" with `settings: "history.diskCeilingMiB" validation failed: value 1
 * below minimum 128` directly under it, wider than the field's column.
 *
 * Suppression is narrow on purpose. It applies only when the caption slot is
 * ALREADY showing the range error for this very value; a rejection the
 * screen did not predict (an unknown key, a transport failure, a rule the
 * declaration does not express) still reaches the user verbatim, because a
 * silent save failure is the worse defect.
 */
export function fieldSaveError(
  decl: Declaration,
  value: number,
  saveError: string | undefined,
  text = '',
): string | undefined {
  if (saveError === undefined) return undefined
  if (decl.control === 'number' && numberRangeError(decl, value) !== undefined) return undefined
  if (decl.control === 'text' && textLengthError(decl, text) !== undefined) return undefined
  return saveError
}

/** A raw settings snapshot from the backend, *before* revision checking. */
export interface SettingsSnapshot {
  values: Record<string, unknown>
  overridden: string[]
  revision: number
}

/**
 * An accepted settings snapshot.
 *
 * Constructible ONLY through `AcceptedSnapshot.accept()`, which enforces the
 * monotonic revision policy (incoming revision >= current).  A private
 * constructor prevents any other construction path — the brand is a compile
 * time guard that makes the authority check unavoidable.
 */
export class AcceptedSnapshot {
  /** Nominal brand — prevents construction outside this module (AD-7 pattern). */
  private readonly __brand!: 'AcceptedSnapshot'

  private constructor(
    readonly values: Record<string, unknown>,
    readonly overridden: ReadonlySet<string>,
    readonly revision: number,
  ) {}

  /**
   * Accept a snapshot if its revision is not older than the current one.
   * Returns `null` when the snapshot is stale — the caller must not overwrite
   * the local mirror with stale data.
   *
   * Policy: monotonic — `incoming.revision >= currentRevision`.
   */
  static accept(currentRevision: number, snapshot: SettingsSnapshot): AcceptedSnapshot | null {
    if (snapshot.revision < currentRevision) return null
    return new AcceptedSnapshot(
      { ...snapshot.values },
      new Set(snapshot.overridden),
      snapshot.revision,
    )
  }

  /**
   * Accept a snapshot unconditionally, ignoring the current revision.
   *
   * Used only on the reconnect path: when the backend restarts the revision
   * counter resets (it is in-memory, ADR-0011 §A.1), and a monotonic check
   * would silently drop the incoming snapshot, leaving the UI showing stale
   * data.
   *
   * This is still an authority-gated entry point — the brand ensures no
   * code can produce an AcceptedSnapshot except through `accept()` or
   * `reset()`.
   */
  static reset(snapshot: SettingsSnapshot): AcceptedSnapshot {
    return new AcceptedSnapshot(
      { ...snapshot.values },
      new Set(snapshot.overridden),
      snapshot.revision,
    )
  }
}

/** Local settings mirror — the writable frontend state. */
export interface SettingsMirror {
  values: Record<string, unknown>
  draftValues: Record<string, unknown>
  overridden: Set<string>
  errors: Record<string, string>
  revision: number
}

/** Create an empty (uninitialised) settings mirror. */
export function createMirror(): SettingsMirror {
  return {
    values: {},
    draftValues: {},
    overridden: new Set(),
    errors: {},
    revision: 0,
  }
}

// ── Save outcome ───────────────────────────────────────────────────────────

/** The result of attempting to save a single setting. */
export type SaveOutcome =
  | { kind: 'accepted'; value: unknown }
  | { kind: 'rejected'; error: string; attemptedValue: unknown }

// ── Revision policy ────────────────────────────────────────────────────────

/**
 * How an incoming snapshot is admitted. The two implementations are
 * `AcceptedSnapshot.accept` (monotonic — the default everywhere) and
 * `AcceptedSnapshot.reset` (reconnect, where the backend's in-memory revision
 * counter may have restarted, ADR-0011 §A.1).
 *
 * The caller supplies the policy; no consumer branches on which one is in
 * force (AD-8: variation lives in the interface, not in a fork).
 */
export type RevisionPolicy = (
  currentRevision: number,
  snapshot: SettingsSnapshot,
) => AcceptedSnapshot | null

/** The normal policy: a snapshot older than the local mirror is refused. */
export const monotonicRevisionPolicy: RevisionPolicy = (currentRevision, snapshot) =>
  AcceptedSnapshot.accept(currentRevision, snapshot)

/**
 * The reconnect policy: the current revision is ignored on purpose, because
 * the backend's counter is in-memory and may have restarted (ADR-0011 §A.1);
 * a monotonic check would silently drop the snapshot and leave the UI stale.
 */
export const reconnectRevisionPolicy: RevisionPolicy = (_currentRevision, snapshot) =>
  AcceptedSnapshot.reset(snapshot)

// ── Reset decision ─────────────────────────────────────────────────────────

export type ResetReason = 'notOverridden'

export interface ResetAllowed {
  canReset: true
}

export interface ResetDenied {
  canReset: false
  reason: ResetReason
}

export type ResetDecision = ResetAllowed | ResetDenied

// ── Pure transition functions ──────────────────────────────────────────────

/**
 * Record the outcome of a save attempt against a settings mirror.
 *
 * On **accepted**: the value is written into `values`, the key is added to
 * `overridden`, and any previous draft/error for this key is cleared.
 *
 * On **rejected**: the attempted value is preserved in `draftValues` (so the
 * user can edit rather than retype), and the error is stored in `errors`.
 *
 * Returns a **new** mirror — the argument is not mutated.
 */
export function recordSaveOutcome(
  mirror: SettingsMirror,
  key: string,
  outcome: SaveOutcome,
): SettingsMirror {
  // Clone all mutable state.
  const nextValues = { ...mirror.values }
  const nextDrafts = { ...mirror.draftValues }
  const nextErrors = { ...mirror.errors }
  const nextOverridden = new Set(mirror.overridden)

  // Always clear stale per-key state before recording the outcome.
  delete nextDrafts[key]
  delete nextErrors[key]

  if (outcome.kind === 'accepted') {
    nextValues[key] = outcome.value
    nextOverridden.add(key)
  } else {
    nextErrors[key] = outcome.error
    nextDrafts[key] = outcome.attemptedValue
  }

  return {
    values: nextValues,
    draftValues: nextDrafts,
    overridden: nextOverridden,
    errors: nextErrors,
    revision: mirror.revision,
  }
}

/**
 * Determine whether a setting can be reset, based on its provenance.
 *
 * A setting is eligible for reset when its key is in the `overridden` set
 * (provenance = customized).  The calling code also guards the UI by control
 * type (secrets never render a provenance badge), but the function itself
 * decides purely on provenance data.
 *
 * Public utility: extracting this means the provenance logic is a single
 * pure function rather than embedded in DOM rendering code.  Tests prove the
 * decision is correct without a DOM.
 */
export function canResetSetting(overridden: ReadonlySet<string>, key: string): ResetDecision {
  if (!overridden.has(key)) return { canReset: false, reason: 'notOverridden' }
  return { canReset: true }
}

/**
 * Whether a setting differs from its default, for the "modified" marker, the
 * per-section counts and the Modified-only filter.
 *
 * Deliberately not the same question as `canResetSetting`. The backend records
 * an override the moment a key is written, so setting a value, changing your
 * mind, and setting it back leaves an override whose value equals the default —
 * and the UI then claimed the setting was modified when nothing about it was.
 * That is what the user sees, and value equality is what they mean.
 *
 * Compared with JSON rather than `===` because a default can be an array or an
 * object; `===` would call every one of those modified forever. Key order
 * within an object is the one thing this does not see through, and settings
 * defaults are declared literals, so their order is stable.
 */
export function isSettingModified(
  overridden: ReadonlySet<string>,
  key: string,
  effective: unknown,
  defaultValue: unknown,
): boolean {
  if (!overridden.has(key)) return false
  if (defaultValue === undefined) return true
  if (effective === defaultValue) return false
  try {
    return JSON.stringify(effective) !== JSON.stringify(defaultValue)
  } catch {
    // Circular or otherwise unserialisable: fall back to the override record,
    // which is the answer that at least never hides a real change.
    return true
  }
}

/**
 * Apply an accepted snapshot to produce a new settings mirror.
 *
 * Clears drafts and errors because a fresh snapshot represents the
 * authoritative server-side state — any previous in-flight edits are no
 * longer relevant.
 */
export function applyAcceptedSnapshot(snapshot: AcceptedSnapshot): SettingsMirror {
  return {
    values: { ...snapshot.values },
    draftValues: {},
    overridden: new Set(snapshot.overridden),
    errors: {},
    revision: snapshot.revision,
  }
}

// ── The notification matrix ────────────────────────────────────────────────

/**
 * The key conventions for one cell of the notification matrix.
 *
 * **The convention is owned by `internal/notify/catalogue.go`** — routing
 * settings use `notifications.route.<kindId>.<channelId>`, while centre
 * settings use `notifications.centre.<kindId>`. Routing keys are offered
 * delivery pairs; centre keys control visibility without delivering anything.
 * This module is the citing half, and it restates the literals because
 * `settings.describe` carries no axis structure: the wire has a flat
 * `Declaration` list and nothing on it says which cell of which grid a key is.
 * Putting the axes on the wire would make every future grid a schema change,
 * so the KEY carries them, as it already did for the section and the group.
 *
 * What this half must never do is name a kind or a channel. It reads whatever
 * ids the keys carry, so a kind the backend adds next year gets its row here
 * with no edit — which is what `sectionBlocks` is tested on.
 */
const ROUTE_SETTING_PREFIX = 'notifications.route.'
const CENTRE_SETTING_PREFIX = 'notifications.centre.'

/**
 * The key a matrix ROW header resolves through: the kind's own label, whose
 * spelling `KindLabelKey` pins in `internal/notify/catalogue.go` from the same
 * id the setting key carries (`notify.kind.<kindId>.label`). The id is what
 * arrives on the wire; the words are the catalogue's.
 */
const rowLabelKey = (rowId: string): string => `notify.kind.${rowId}.label`

/**
 * The key a matrix COLUMN header resolves through. Columns are delivery
 * channels — `internal/notify/catalogue.go`'s `ChannelBanner`/`ChannelToast`
 * — plus the centre-visibility pseudo-column `parseNotificationMatrixSettingKey`
 * names `centre`, so the family is named for the column rather than for the
 * channel: one key per column id, no special case for the one that is not a
 * delivery channel.
 */
const columnLabelKey = (columnId: string): string => `notify.column.${columnId}.label`

/** The separator declaration labels put between the two halves of a cell label. */
const MATRIX_LABEL_SEPARATOR = ' → '

/** The two ids a matrix cell key carries: its row (the kind) and its column. */
export interface NotificationMatrixCell {
  rowId: string
  columnId: string
}

/**
 * The ids in a notification-matrix cell key, or `null` when the key is not one.
 *
 * `null` is not a discard: a key under either namespace that does not parse is a
 * malformed cell, and `sectionBlocks` renders it as an ordinary setting row so
 * the control stays operable and visible. A malformed key that vanished into a
 * grid nobody could see is the failure this refusal exists to prevent.
 */
export function parseNotificationMatrixSettingKey(key: string): NotificationMatrixCell | null {
  let rowId: string
  let columnId: string

  if (key.startsWith(ROUTE_SETTING_PREFIX)) {
    const parts = key.slice(ROUTE_SETTING_PREFIX.length).split('.')
    if (parts.length !== 2) return null
    ;[rowId, columnId] = parts
  } else if (key.startsWith(CENTRE_SETTING_PREFIX)) {
    const parts = key.slice(CENTRE_SETTING_PREFIX.length).split('.')
    if (parts.length !== 1) return null
    rowId = parts[0]
    columnId = 'centre'
  } else {
    return null
  }

  if (rowId === '' || columnId === '') return null
  return { rowId, columnId }
}

/** One axis entry of a matrix: the id from the key, and what its header says —
 *  the translation key the surface resolves at render, plus the English the
 *  wire carried as the fallback for a key with no entry. */
interface MatrixAxis {
  id: string
  /** Resolved by the surface, at render, through the active catalogue. */
  labelKey: string
  /** The English fallback: the half a cell's label carried, or the id when
   *  the label does not carry one. */
  english: string
}

/** A matrix of toggles, derived entirely from the declarations it was built from. */
export interface SettingsMatrix {
  /** Rows in first-seen order — the order the backend declared them in. */
  rows: MatrixAxis[]
  /** Columns in first-seen order, for the same reason. */
  columns: MatrixAxis[]
  /**
   * The declaration where a row meets a column, or `undefined` when the backend
   * offers no such pair. Absence is the answer on purpose: the catalogue does not
   * offer a pair its trust bound forbids, so there is nothing to render and nothing
   * to refuse (ADR-0047 §3, plan D3).
   */
  cell(rowId: string, columnId: string): Declaration | undefined
}

/**
 * One piece of a rendered section: either a single setting, or the whole matrix its
 * cells collapse into.
 */
export type SectionBlock =
  { kind: 'setting'; decl: Declaration } | { kind: 'matrix'; matrix: SettingsMatrix }

/**
 * Lay a section's declarations out as blocks, in declaration order.
 *
 * Every cell of the section folds into ONE matrix block, placed where the first cell
 * stood; everything else stays a setting in the position it was declared in. A section
 * with no cells therefore comes back exactly as it went in, which is every section but
 * one.
 */
export function sectionBlocks(decls: readonly Declaration[]): SectionBlock[] {
  const rows: MatrixAxis[] = []
  const columns: MatrixAxis[] = []
  const byRow = new Map<string, Map<string, Declaration>>()

  const blocks: SectionBlock[] = []
  let matrixAt = -1

  for (const decl of decls) {
    const at = parseNotificationMatrixSettingKey(decl.key)
    // A cell key on anything but a toggle is not a cell of a toggle matrix. It
    // renders as an ordinary row rather than being dropped — the same refusal
    // parseNotificationMatrixSettingKey makes, for the same reason.
    if (at === null || decl.control !== 'toggle') {
      blocks.push({ kind: 'setting', decl })
      continue
    }

    // The axis HEADERS come from keys minted off the id — never from a split
    // of the English label (nocx-dej6.3.8's review: a Russian column read
    // English because the split read Go's prose). The split survives only as
    // the English fallback for a key the catalogue does not carry.
    const [rowLabel, columnLabel] = splitCellLabel(decl.label)
    if (!byRow.has(at.rowId)) {
      byRow.set(at.rowId, new Map())
      rows.push({
        id: at.rowId,
        labelKey: rowLabelKey(at.rowId),
        english: rowLabel ?? at.rowId,
      })
    }
    if (!columns.some((c) => c.id === at.columnId)) {
      columns.push({
        id: at.columnId,
        labelKey: columnLabelKey(at.columnId),
        english: columnLabel ?? at.columnId,
      })
    }

    const row = byRow.get(at.rowId)!
    if (!row.has(at.columnId)) row.set(at.columnId, decl)

    if (matrixAt === -1) {
      matrixAt = blocks.length
      blocks.push({
        kind: 'matrix',
        matrix: {
          rows,
          columns,
          cell: (rowId, columnId) => byRow.get(rowId)?.get(columnId),
        },
      })
    }
  }

  return blocks
}

/**
 * The two halves of a cell's label, or `undefined` for a half the label does not
 * carry — the English FALLBACK for an axis header whose catalogue entry is
 * missing, never the header's own source (see `rowLabelKey`/`columnLabelKey`).
 *
 * The label is display text, so it may never decide whether a control appears: a
 * declaration whose label has lost the separator still gets its cell, with the id
 * standing in for the missing half. Only the KEY decides placement.
 */
function splitCellLabel(label: string): [string | undefined, string | undefined] {
  const at = label.indexOf(MATRIX_LABEL_SEPARATOR)
  if (at === -1) return [label === '' ? undefined : label, undefined]
  const before = label.slice(0, at)
  const after = label.slice(at + MATRIX_LABEL_SEPARATOR.length)
  return [before === '' ? undefined : before, after === '' ? undefined : after]
}
