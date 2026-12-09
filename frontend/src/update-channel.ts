/**
 * update-channel — the one place that turns the stored `update.channel` setting
 * into the channel the next check applies (nocx-1ebrs.35.1, ADR-0097), and the
 * one place that decides what a FAILED read of it means (nocx-vh2hr.1.35).
 *
 * The setting is stored by the backend's settings store and the check runs in
 * the window, so the renderer hands the stored value across before every check
 * (update-check.ts, `runOnce`). Until nocx-vh2hr.1.35 that hand-over caught a
 * failed read and answered `stable`: a backend restarting, a reconnect or a
 * wake from sleep was indistinguishable from a person choosing the stable
 * channel, so a nightly window checked the stable manifest, found nothing, and
 * — once `up-to-date` began clearing the offer — threw away the nightly offer it
 * really held.
 *
 * A read that fails is now a failure of the CHECK, carrying the store's own
 * words into the failed-check path update-check.ts already has for a channel it
 * could not apply. It is never a channel choice, and it is not remembered as
 * one: `last()` keeps the last channel the store actually confirmed.
 */

import type { UpdateChannelBridge } from './update-check'

export interface UpdateChannelSource {
  /** The stored `update.channel` value, as the settings store holds it.
   *  `undefined`, empty and non-string are all "unset" — the store's declared
   *  default decides, and this bridge answers `stable`. */
  stored: () => Promise<unknown>
  /** Hands a channel to the updater, so the next check fetches that manifest. */
  apply: (channel: string) => Promise<void>
}

export interface WindowUpdateChannelBridge extends UpdateChannelBridge {
  /** The last channel the store confirmed; `stable` before the first read and
   *  unchanged by a read that failed. The composition root compares a settings
   *  change against it, so a check it just ran is not run again. */
  last: () => string
}

export function createUpdateChannelBridge(source: UpdateChannelSource): WindowUpdateChannelBridge {
  let last = 'stable'
  return {
    last: () => last,
    resolve: async () => {
      let stored: unknown
      try {
        stored = await source.stored()
      } catch (error) {
        throw new Error(
          `the update channel could not be read: ${error instanceof Error ? error.message : String(error)}`,
        )
      }
      const channel = typeof stored === 'string' && stored !== '' ? stored : 'stable'
      last = channel
      return channel
    },
    apply: (channel) => source.apply(channel),
  }
}
