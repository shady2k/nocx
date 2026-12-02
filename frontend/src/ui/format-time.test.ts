// The clock half of a transfer's wording. One owner, so "14 s" and
// "2 min ago" mean the same thing in every surface that prints them.
import { describe, expect, it, vi } from 'vitest'
import {
  formatClock,
  formatDuration,
  formatElapsed,
  formatExactMs,
  formatRelativeTime,
  formatTimestamp,
  type ElapsedLabels,
} from './format-time'

describe('how long it took', () => {
  it('counts milliseconds under a second, because the question is whether it was instant', () => {
    expect(formatDuration(0)).toBe('0 ms')
    expect(formatDuration(120)).toBe('120 ms')
    expect(formatDuration(999)).toBe('999 ms')
  })

  it('keeps one decimal under ten seconds, where it still distinguishes two transfers', () => {
    expect(formatDuration(1000)).toBe('1.0 s')
    expect(formatDuration(3450)).toBe('3.5 s')
  })

  it('drops the decimal above ten seconds, where nobody is reading it', () => {
    expect(formatDuration(14_000)).toBe('14 s')
    expect(formatDuration(42_400)).toBe('42 s')
  })

  it('never prints a value its own unit cannot hold', () => {
    // 59.6 s rounds to 60 seconds, and "60 s" is a minute wearing the wrong
    // label. The unit is decided on the ROUNDED value for exactly this.
    expect(formatDuration(59_600)).toBe('1 min')
  })

  it('splits minutes and hours, and drops an empty remainder', () => {
    expect(formatDuration(90_000)).toBe('1 min 30 s')
    expect(formatDuration(120_000)).toBe('2 min')
    expect(formatDuration(3_600_000)).toBe('1 h')
    expect(formatDuration(3_780_000)).toBe('1 h 3 min')
  })

  it('says nothing rather than "NaN s" for a duration that is not one', () => {
    expect(formatDuration(-1)).toBe('')
    expect(formatDuration(Number.NaN)).toBe('')
    expect(formatDuration(Number.POSITIVE_INFINITY)).toBe('')
  })
})

describe('compact elapsed time (formatElapsed)', () => {
  const MINUTE = 60_000
  const HOUR = 60 * MINUTE
  const DAY = 24 * HOUR

  it('keeps milliseconds below a second and tenths of a second under a minute', () => {
    expect(formatElapsed(0)).toBe('0ms')
    expect(formatElapsed(27)).toBe('27ms')
    expect(formatElapsed(12_800)).toBe('12.8s')
  })

  it('steps through minutes, hours and days without overflowing a unit', () => {
    expect(formatElapsed(MINUTE)).toBe('1m 0s')
    expect(formatElapsed(43 * MINUTE + 8_000)).toBe('43m 8s')
    expect(formatElapsed(HOUR)).toBe('1h 0m')
    expect(formatElapsed(5_230_900)).toBe('1h 27m')
    expect(formatElapsed(2 * HOUR + 47 * MINUTE)).toBe('2h 47m')
    expect(formatElapsed(DAY)).toBe('1d 0h')
    expect(formatElapsed(DAY + 3 * HOUR)).toBe('1d 3h')
    expect(formatElapsed(7 * DAY)).toBe('7d 0h')
  })

  it('accepts localized unit templates without importing i18n into ui/', () => {
    const ruLabels: ElapsedLabels = {
      ms: (v) => `${v} мс`,
      seconds: (v) => `${v} с`,
      minutes: (m, s) => `${m} мин ${s} с`,
      hours: (h, m) => `${h} ч ${m} мин`,
      days: (d, h) => `${d} д ${h} ч`,
    }
    expect(formatElapsed(27, ruLabels)).toBe('27 мс')
    expect(formatElapsed(12_800, ruLabels)).toBe('12.8 с')
    expect(formatElapsed(43 * MINUTE + 8_000, ruLabels)).toBe('43 мин 8 с')
    expect(formatElapsed(2 * HOUR + 47 * MINUTE, ruLabels)).toBe('2 ч 47 мин')
    expect(formatElapsed(DAY + 3 * HOUR, ruLabels)).toBe('1 д 3 ч')
  })

  it('says nothing for negative or non-finite spans', () => {
    expect(formatElapsed(-1)).toBe('')
    expect(formatElapsed(Number.NaN)).toBe('')
    expect(formatElapsed(Number.POSITIVE_INFINITY)).toBe('')
  })
})

describe('elapsed rounding boundaries', () => {
  it('switches units when rounding reaches the next unit', () => {
    expect(formatElapsed(999.4)).toBe('999ms')
    expect(formatElapsed(999.5)).toBe('1.0s')
    expect(formatElapsed(59_949)).toBe('59.9s')
    expect(formatElapsed(59_999)).toBe('1m 0s')
    expect(formatElapsed(60_000)).toBe('1m 0s')
  })
})

describe('exact milliseconds and stopwatch clock', () => {
  it('formats rounded exact milliseconds for hover titles', () => {
    expect(formatExactMs(0)).toBe('0ms')
    expect(formatExactMs(1234.6)).toBe('1235ms')
    expect(formatExactMs(-1)).toBe('')
    expect(formatExactMs(Number.NaN)).toBe('')
  })

  it('formats stopwatch spans as m:ss under an hour and h:mm:ss from an hour on', () => {
    expect(formatClock(-500)).toBe('0:00')
    expect(formatClock(Number.NaN)).toBe('0:00')
    expect(formatClock(2000)).toBe('0:02')
    expect(formatClock(65_000)).toBe('1:05')
    expect(formatClock(3_599_000)).toBe('59:59')
    expect(formatClock(3_600_000)).toBe('1:00:00')
    expect(formatClock(5_230_900)).toBe('1:27:10')
  })
})

describe('when it happened', () => {
  const NOW = 1_700_000_000_000

  it('reads "just now" for the first three quarters of a minute', () => {
    expect(formatRelativeTime(NOW, NOW)).toBe('just now')
    expect(formatRelativeTime(NOW - 44_000, NOW)).toBe('just now')
  })

  it('steps to minutes, then hours, then days', () => {
    expect(formatRelativeTime(NOW - 60_000, NOW)).toBe('1 min ago')
    expect(formatRelativeTime(NOW - 5 * 60_000, NOW)).toBe('5 min ago')
    expect(formatRelativeTime(NOW - 2 * 3_600_000, NOW)).toBe('2 h ago')
    expect(formatRelativeTime(NOW - 3 * 86_400_000, NOW)).toBe('3 d ago')
  })

  it('reads a moment in the future as "just now", not as a negative age', () => {
    // Two clocks with nothing synchronising them: the store's, which stamps
    // the record, and the surface's, which ticks. A few milliseconds of
    // skew is ordinary, and "in -1 min" would be a fault report about
    // arithmetic rather than an answer to the question asked.
    expect(formatRelativeTime(NOW + 5_000, NOW)).toBe('just now')
  })

  it('says nothing when either end of the comparison is not a time', () => {
    expect(formatRelativeTime(Number.NaN, NOW)).toBe('')
    expect(formatRelativeTime(NOW, Number.NaN)).toBe('')
  })
})

describe('the exact moment, for the hover behind the label', () => {
  it('is English with a 24-hour clock whatever locale the engine defaults to', () => {
    // A Russian default, the way the owner's WebView answered: the clock chip
    // read "пн, 14 сент. 21:04:04" in an English UI (spec §1, §5.4).
    const RealFormat = Intl.DateTimeFormat
    const format = vi
      .spyOn(Intl, 'DateTimeFormat')
      .mockImplementation(
        (locales?: Intl.LocalesArgument, options?: Intl.DateTimeFormatOptions) =>
          new RealFormat(locales ?? 'ru-RU', options),
      )
    const toLocale = vi.spyOn(Date.prototype, 'toLocaleString').mockImplementation(function (
      this: Date,
    ) {
      return new RealFormat('ru-RU', { dateStyle: 'short', timeStyle: 'medium' }).format(this)
    })
    try {
      expect(formatTimestamp(new Date(2026, 8, 14, 19, 32, 23).getTime())).toBe(
        '14 Sep 2026, 19:32:23',
      )
      expect(formatTimestamp(new Date(2026, 0, 5, 0, 4, 9).getTime())).toBe('5 Jan 2026, 00:04:09')
    } finally {
      format.mockRestore()
      toLocale.mockRestore()
    }
  })

  it('says nothing for a non-time', () => {
    expect(formatTimestamp(Number.NaN)).toBe('')
  })
})
