// How a transfer's CLOCK is worded — when something happened and how long
// it took. The other half of `format-bytes.ts`, and here for the same
// reason: "14 s" and "2 min ago" are exactly the derivations that get
// rewritten slightly differently in every surface that needs them, and then
// two places disagree about when an hour starts.
//
// A finished operation row wants three facts and this module owns two of
// them; `format-bytes.ts` owns the third and composes the line, so a caller
// asks one function and never assembles the sentence itself.
//
// ## Relative, not absolute, and why
//
// The operations list is read MINUTES after the work finished far more
// often than days after: somebody starts a 400 MB upload, does something
// else, and comes back to see whether it landed. "2 min ago" answers that
// without knowing what time it is now; "14:32" makes the reader do the
// subtraction, and does it worst in the case the list is actually for.
//
// The cost is that a relative label goes stale where an absolute one cannot
// — "just now" is a lie ninety seconds later if nothing repaints — so the
// clock is a PARAMETER here and the surface owns a ticking one
// (operations-view.tsx). A relative label with no clock behind it is the
// soft degrade AGENTS.md forbids, in miniature.
//
// The absolute form is not dropped; it rides the row's `title`, which is
// where a reader who wants the exact moment looks.

const SECOND = 1000
const MINUTE = 60 * SECOND
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

/**
 * How long something took.
 *
 * The precision follows the magnitude, because the question changes with
 * it: under a second a person is asking whether it was instant, so
 * milliseconds; under ten seconds one decimal still distinguishes two
 * transfers; above that nobody cares about the fraction. Empty for a
 * duration that is not a duration — negative, or not a number — rather than
 * printing "NaN s".
 */
export function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return ''
  if (ms < SECOND) return `${Math.round(ms)} ms`
  if (ms < 10 * SECOND) return `${(ms / SECOND).toFixed(1)} s`
  // Rounded to seconds FIRST and branched on the result, so 59.6 s reads
  // "1 min" rather than "60 s" — the boundary is where a unit label is
  // decided, and deciding it on the unrounded value prints a value the
  // unit cannot hold.
  const seconds = Math.round(ms / SECOND)
  if (seconds < 60) return `${seconds} s`
  const minutes = Math.floor(seconds / 60)
  const restSeconds = seconds % 60
  if (minutes < 60) return restSeconds === 0 ? `${minutes} min` : `${minutes} min ${restSeconds} s`
  const hours = Math.floor(minutes / 60)
  const restMinutes = minutes % 60
  return restMinutes === 0 ? `${hours} h` : `${hours} h ${restMinutes} min`
}

/** Localized unit templates for `formatElapsed`. Passed from
 *  `i18n/kit-labels.ts` because `ui/` never imports the i18n layer (Rule 8,
 *  ADR-0014). Defaults to the compact English wording when omitted. */
export interface ElapsedLabels {
  readonly ms: (value: number) => string
  readonly seconds: (value: string) => string
  readonly minutes: (minutes: number, seconds: number) => string
  readonly hours: (hours: number, minutes: number) => string
  readonly days: (days: number, hours: number) => string
}

const DEFAULT_ELAPSED_LABELS: ElapsedLabels = {
  ms: (value) => `${value}ms`,
  seconds: (value) => `${value}s`,
  minutes: (minutes, seconds) => `${minutes}m ${seconds}s`,
  hours: (hours, minutes) => `${hours}h ${minutes}m`,
  days: (days, hours) => `${days}d ${hours}h`,
}

/** Compact elapsed time — the ONE formatter for command blocks (running or
 *  finished), the connection head, recall detail, and API run timings
 *  (nocx-ouru5.1.7, ALX-2542).
 *
 *  Under a second: whole milliseconds ("27ms"), because "0.0s" says the
 *  measurement never happened (spec 2026-09-15 §1.7 round 3). Under a minute:
 *  tenths of a second ("12.8s"). Above that: minutes+seconds, hours+minutes,
 *  days+hours, rounded down so no unit ever holds a value the unit above it
 *  carries. Empty for non-finite or negative spans rather than "NaNm". */
export function formatElapsed(ms: number, labels: ElapsedLabels = DEFAULT_ELAPSED_LABELS): string {
  if (!Number.isFinite(ms) || ms < 0) return ''
  if (ms < SECOND && Math.round(ms) < SECOND) return labels.ms(Math.round(ms))
  if (ms < MINUTE && Number((ms / SECOND).toFixed(1)) < 60) {
    return labels.seconds((ms / SECOND).toFixed(1))
  }
  ms = Math.max(ms, MINUTE)
  const minutes = Math.floor(ms / MINUTE)
  if (ms < HOUR) return labels.minutes(minutes, Math.floor((ms % MINUTE) / SECOND))
  const hours = Math.floor(ms / HOUR)
  if (ms < DAY) return labels.hours(hours, minutes % 60)
  return labels.days(Math.floor(ms / DAY), hours % 24)
}

/** Exact rounded millisecond figure for hover titles — owned here so no
 *  surface formats `${ms.toFixed(0)}ms` by hand. */
export function formatExactMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return ''
  return `${ms.toFixed(0)}ms`
}

/** Stopwatch clock (`m:ss`, or `h:mm:ss` once an hour is reached) for live
 *  wait states in ConnectionHead (`opening`, `stalled`, `reconnecting`).
 *  Clamps negative clock skew and non-finite inputs to `0:00`. */
export function formatClock(ms: number): string {
  const total = Number.isFinite(ms) ? Math.max(0, Math.floor(ms / SECOND)) : 0
  const hours = Math.floor(total / 3600)
  const minutes = Math.floor((total % 3600) / 60)
  const seconds = total % 60
  if (hours > 0) return `${hours}:${two(minutes)}:${two(seconds)}`
  return `${minutes}:${two(seconds)}`
}

/**
 * When something happened, against a clock the caller supplies.
 *
 * `now` is a parameter and never `Date.now()` read inside: a surface that
 * renders this has to repaint it as it ages, so it owns the clock, and a
 * test that could not move the clock could only assert "just now".
 *
 * A moment in the FUTURE reads as "just now" rather than as a negative age.
 * The two clocks here are the store's and the surface's and nothing
 * synchronises them, so a few milliseconds of skew is ordinary; "in -1 min"
 * would be a fault report about arithmetic, which is not what the reader
 * asked.
 */
export function formatRelativeTime(at: number, now: number): string {
  if (!Number.isFinite(at) || !Number.isFinite(now)) return ''
  const age = Math.max(0, now - at)
  if (age < 45 * SECOND) return 'just now'
  if (age < 90 * SECOND) return '1 min ago'
  if (age < HOUR) return `${Math.round(age / MINUTE)} min ago`
  if (age < DAY) return `${Math.round(age / HOUR)} h ago`
  return `${Math.round(age / DAY)} d ago`
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']
const two = (n: number): string => String(n).padStart(2, '0')

/** The exact moment, in English, on a 24-hour clock, in the reader's time zone.
 *
 *  Two callers, and they want it for opposite reasons. An operation row wants
 *  the hover detail behind a relative label — there, this is never the label
 *  itself, because the list is read minutes after the work finished and the
 *  reader would have to do the subtraction. A RECORD wants the opposite: the
 *  Skills card dates when a skill's bytes were taken, and that is read months
 *  later, where "312 d ago" is the form that makes the reader do arithmetic.
 *
 *  So the rule is not "absolute is for hovers" but "relative for what just
 *  happened, absolute for what is on file", and this function is the one
 *  owner of the absolute form either way.
 *
 *  Built by hand, not through Intl: the UI is English, and the engine's
 *  default locale is the WebView's — which is how "пн, 14 сент. 21:04:04"
 *  reached an English screen (spec 2026-09-14 §5.4). Even with an explicit
 *  'en-GB', ICU versions disagree on the month ("Sep" vs "Sept"), and the two
 *  engines this ships on carry different ICUs. */
export function formatTimestamp(at: number): string {
  if (!Number.isFinite(at)) return ''
  const d = new Date(at)
  return `${d.getDate()} ${MONTHS[d.getMonth()]} ${d.getFullYear()}, ${two(d.getHours())}:${two(d.getMinutes())}:${two(d.getSeconds())}`
}
