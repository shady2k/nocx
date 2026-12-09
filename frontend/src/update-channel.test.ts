import { describe, expect, it, vi } from 'vitest'

import { createUpdateChannelBridge } from './update-channel'

/**
 * The persisted update channel's road into the window (nocx-1ebrs.35.1) and the
 * one place that decides what a FAILED read of it means (nocx-vh2hr.1.35).
 *
 * The defect: `resolve` caught a failed settings read and answered `stable`, so
 * a backend restarting, a reconnect or a wake from sleep was indistinguishable
 * from a person choosing the stable channel. The window then checked the wrong
 * manifest — and, with a check that answered `up-to-date` clearing the offer,
 * threw away a nightly offer it really held.
 */
describe('createUpdateChannelBridge (nocx-vh2hr.1.35)', () => {
  it('hands the stored channel across, and remembers the one it confirmed', async () => {
    const apply = vi.fn().mockResolvedValue(undefined)
    const bridge = createUpdateChannelBridge({
      stored: () => Promise.resolve('nightly'),
      apply,
    })

    await expect(bridge.resolve()).resolves.toBe('nightly')
    expect(bridge.last()).toBe('nightly')

    await bridge.apply('stable')
    expect(apply).toHaveBeenCalledWith('stable')
  })

  it('answers stable only when the store really holds no channel', async () => {
    const bridge = (stored: () => Promise<unknown>) =>
      createUpdateChannelBridge({ stored, apply: vi.fn().mockResolvedValue(undefined) })

    await expect(bridge(() => Promise.resolve(undefined)).resolve()).resolves.toBe('stable')
    await expect(bridge(() => Promise.resolve('')).resolve()).resolves.toBe('stable')
    await expect(bridge(() => Promise.resolve(42)).resolve()).resolves.toBe('stable')
  })

  it('refuses to answer a channel when the store could not be read', async () => {
    const bridge = createUpdateChannelBridge({
      stored: () => Promise.reject(new Error('backend restarting')),
      apply: vi.fn().mockResolvedValue(undefined),
    })

    // NOT 'stable': that is a channel choice nobody made, and the check would
    // fetch the wrong manifest with no sign that anything went wrong.
    await expect(bridge.resolve()).rejects.toThrow('update channel could not be read')
    await expect(bridge.resolve()).rejects.toThrow('backend restarting')
  })

  it('keeps the last channel it confirmed when a later read fails', async () => {
    let stored = (): Promise<unknown> => Promise.resolve('nightly')
    const bridge = createUpdateChannelBridge({
      stored: () => stored(),
      apply: vi.fn().mockResolvedValue(undefined),
    })
    await bridge.resolve()
    expect(bridge.last()).toBe('nightly')

    stored = () => Promise.reject(new Error('socket closed'))
    await expect(bridge.resolve()).rejects.toThrow()
    expect(bridge.last()).toBe('nightly')
  })
})
