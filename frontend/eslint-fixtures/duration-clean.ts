// Positive control fixture for `nocx/no-custom-duration-formatter` (ALX-2542).
// Every expression below is legitimate and must produce zero reports:
//   - delegating to `ui/format-time`
//   - non-time `.toFixed(...)` (bytes, percentages, CSS units, plain numbers)
//   - i18n unit templates in `kit-labels.ts` that forward an already-formatted value

import { formatElapsed } from '../ui/format-time'

declare function t(key: string, fallback: string, params?: Record<string, unknown>): string

export function renderCleanValues(bytes: number, share: number, ms: number): string[] {
  const rounded = Number(share.toFixed(4))
  return [
    `Connected · ${formatElapsed(ms)}`,
    `${(bytes / (1024 * 1024)).toFixed(1)}MB`,
    `${(bytes / 1024).toFixed(1)}KB`,
    `${(share * 100).toFixed(1)}%`,
    `${rounded.toFixed(2)}px`,
    t('scrollback.duration.seconds', '{value}s', { value: '12.8' }),
  ]
}
