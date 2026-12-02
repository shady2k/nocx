// Negative fixture for `nocx/no-custom-duration-formatter` (ALX-2542).
// Deliberately broken — linted only by `src/eslint-fixture-gate.test.ts`
// through the exported `durationFormatterBlocks` fragment.
//
// Every declaration and hand-formatted duration expression below must fire
// `nocx/no-custom-duration-formatter` when linted outside `src/ui/format-time.ts`.

declare function t(key: string, fallback: string, params?: Record<string, unknown>): string

// 1. Custom duration/elapsed/clock formatter declarations.
export function formatDuration(ms: number): string {
  return String(ms)
}

export function formatElapsed(ms: number): string {
  return String(ms)
}

export const formatClock = (ms: number): string => String(ms)

// 2. Manual `.toFixed(...)` paired with time units.
export function renderBadTimers(elapsed: number, tenths: number): string[] {
  return [
    `Connected · ${(elapsed / 1000).toFixed(1)} s`,
    `${elapsed.toFixed(0)}ms`,
    `${tenths % 10 === 0 ? tenths / 10 : (tenths / 10).toFixed(1)}s`,
    (elapsed / 1000).toFixed(1) + ' s',
    `${(elapsed / 1000).toFixed(1)} с`,
    t('scrollback.duration.seconds', '{value}s', { value: (elapsed / 1000).toFixed(1) }),
  ]
}
