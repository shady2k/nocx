// @vitest-environment jsdom
/**
 * update-check — what the last automatic check did (nocx-1ebrs.36).
 *
 * The bead: 0.6.0's updater panicked on every check and the startup catch
 * swallowed it, so no user was ever told anything — not about an available
 * update, and not about a check that failed. These assert the owner of that
 * outcome: a failure is recorded with its cause and logged at warn, a
 * successful check clears it, and an available update still reaches the
 * notice.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { createUpdateCheck } from './update-check'
import { createUpdateChannelBridge } from './update-channel'
import type { UpdateController } from './update-controller'

const NOTES_URL = 'https://example.com/releases/0.7.0'
const checkForUpdate = vi.fn<() => Promise<unknown>>()
const { logWarn } = vi.hoisted(() => ({ logWarn: vi.fn() }))

vi.mock('./log', () => ({
  log: { warn: logWarn, info: vi.fn(), error: vi.fn(), debug: vi.fn() },
}))

vi.mock('../bindings/github.com/shady2k/nocx/wailsapp', () => ({
  CheckForUpdate: () => checkForUpdate(),
}))

function fakeNotice() {
  return {
    showAvailable: vi.fn(),
    clearAvailable: vi.fn(),
  } satisfies Pick<UpdateController, 'showAvailable' | 'clearAvailable'>
}

beforeEach(() => {
  checkForUpdate.mockReset()
  logWarn.mockClear()
})

describe('createUpdateCheck', () => {
  it('records the reason when the check fails, and logs it at warn', async () => {
    checkForUpdate.mockRejectedValue(new Error('fetch manifest: unexpected status 500'))
    const notice = fakeNotice()
    const check = createUpdateCheck(notice)

    await check.run()

    expect(check.error()).toBe('fetch manifest: unexpected status 500')
    expect(logWarn).toHaveBeenCalledWith(
      'update check failed',
      expect.objectContaining({ reason: 'fetch manifest: unexpected status 500' }),
    )
    expect(notice.showAvailable).not.toHaveBeenCalled()
  })

  it('reports an available update through the notice and clears a stale failure', async () => {
    const notice = fakeNotice()
    const check = createUpdateCheck(notice)

    // A first, failing check leaves its reason behind.
    checkForUpdate.mockRejectedValueOnce(new Error('dns is down'))
    await check.run()
    expect(check.error()).toBe('dns is down')

    // The next successful check reports the update and clears it.
    checkForUpdate.mockResolvedValue({
      Version: '0.6.1',
      NotesURL: 'https://example.com/n',
      Channel: 'stable',
      Commit: '',
      BuiltAt: '',
      BuildNumber: '',
      OfferID: 'stable-offer',
      HelperProtocolImpact: 'unknown',
    })
    await check.run()

    expect(notice.showAvailable).toHaveBeenCalledWith('0.6.1', 'https://example.com/n', {
      channel: 'stable',
      offerId: 'stable-offer',
      helperProtocolImpact: 'unknown',
      build: { commit: '', builtAt: '', number: '' },
    })
    expect(check.error()).toBeNull()
  })

  it('hands the notice the offered build the manifest named (nocx-vh2hr.1.5)', async () => {
    const notice = fakeNotice()
    const check = createUpdateCheck(notice)
    // A nightly of the version already installed: only the build tells the two
    // apart, so the check must not drop it on the way to the notice.
    checkForUpdate.mockResolvedValue({
      Version: '0.8.1',
      NotesURL: 'https://github.com/shady2k/nocx/compare/aaa...bbb',
      Channel: 'nightly',
      Commit: '60caa03d' + 'b'.repeat(32),
      BuiltAt: '2026-10-30T07:50:35Z',
      BuildNumber: '202610300750',
      OfferID: 'nightly-offer',
      HelperProtocolImpact: 'changes',
    })

    await check.run()

    expect(notice.showAvailable).toHaveBeenCalledWith(
      '0.8.1',
      'https://github.com/shady2k/nocx/compare/aaa...bbb',
      {
        channel: 'nightly',
        offerId: 'nightly-offer',
        helperProtocolImpact: 'changes',
        build: {
          commit: '60caa03d' + 'b'.repeat(32),
          builtAt: '2026-10-30T07:50:35Z',
          number: '202610300750',
        },
      },
    )
  })

  it('treats a check that found nothing as a success, not a failure', async () => {
    checkForUpdate.mockResolvedValue(null)
    const notice = fakeNotice()
    const check = createUpdateCheck(notice)

    await check.run()

    expect(check.error()).toBeNull()
    expect(notice.showAvailable).not.toHaveBeenCalled()
  })
})

// ── The check and the offer it holds are one truth (nocx-vh2hr.1.35) ────────
//
// The defect: a check that answered `up-to-date` set nothing but the outcome,
// so the `available` offer the window already held — its indicator, its notice
// and the id a failed apply retried — outlived the check that had stopped
// offering it. The backend had dropped the offer, refused it by id, and the
// person clicked the same dead id for as long as the window stayed open.
describe('createUpdateCheck keeps the offer and the check in step', () => {
  it('clears the available offer when the check finds nothing', async () => {
    checkForUpdate.mockResolvedValue(null)
    const notice = fakeNotice()
    const check = createUpdateCheck(notice)

    await check.run()

    expect(notice.clearAvailable).toHaveBeenCalledTimes(1)
  })

  it('leaves the offer alone when the check itself failed', async () => {
    checkForUpdate.mockRejectedValue(new Error('fetch manifest: unexpected status 500'))
    const notice = fakeNotice()
    const check = createUpdateCheck(notice)

    await check.run()

    // An error is not "there is no update": taking the offer away would tell a
    // person their update vanished because the network blinked.
    expect(notice.clearAvailable).not.toHaveBeenCalled()
  })

  it('offers what the next check finds even though the saved channel never changed (cold start, review major 1)', async () => {
    // The cold start's check ran before the socket existed and failed on the
    // channel read. The connection that followed sees `stable` equal to the
    // channel the bridge already knows, so only the schedule's readiness can
    // run this second check — and it must find the offer.
    let connected = false
    const bridge = createUpdateChannelBridge({
      stored: () =>
        connected ? Promise.resolve('stable') : Promise.reject(new Error('no socket yet')),
      apply: vi.fn().mockResolvedValue(undefined),
    })
    const notice = fakeNotice()
    const check = createUpdateCheck(notice, bridge)

    checkForUpdate.mockResolvedValue({
      Version: '0.10.2',
      NotesURL: NOTES_URL,
      Channel: 'stable',
      Commit: '',
      BuiltAt: '',
      BuildNumber: '',
      OfferID: 'stable-offer',
      HelperProtocolImpact: 'matches',
    })

    await check.run()
    expect(check.error()).toContain('update channel:')
    expect(checkForUpdate).not.toHaveBeenCalled()
    expect(bridge.last()).toBe('stable')

    connected = true
    await check.run()

    expect(check.error()).toBeNull()
    expect(notice.showAvailable).toHaveBeenCalledWith(
      '0.10.2',
      NOTES_URL,
      expect.objectContaining({ channel: 'stable', offerId: 'stable-offer' }),
    )
  })

  it('treats an unreadable update.channel as a failed check, never as stable', async () => {
    const notice = fakeNotice()
    const bridge = createUpdateChannelBridge({
      stored: () => Promise.reject(new Error('backend restarting')),
      apply: vi.fn().mockResolvedValue(undefined),
    })
    const check = createUpdateCheck(notice, bridge)

    await expect(check.run()).resolves.toBeNull()

    // No check is run at all: asking the default manifest on a failed read is
    // what dressed the failure up as a channel choice in the first place.
    expect(checkForUpdate).not.toHaveBeenCalled()
    expect(bridge.last()).toBe('stable')
    expect(check.error()).toContain('update channel:')
    expect(check.error()).toContain('backend restarting')
    expect(notice.showAvailable).not.toHaveBeenCalled()
    // And the offer the window holds survives: a failed read says nothing
    // about which build is being offered.
    expect(notice.clearAvailable).not.toHaveBeenCalled()
  })
})

// ── What the check found, for the surface a person asks (nocx-1ebrs.55) ────
//
// About's Check for updates needs an answer it can put on the page: what the
// last check found, and which channel it asked. These live on the SAME owner
// that runs the check, so the startup check, the interval and the button all
// report through one truth rather than three that agree until they don't.
describe('createUpdateCheck outcomes (nocx-1ebrs.55)', () => {
  it('resolves up-to-date with the channel the check ran against', async () => {
    checkForUpdate.mockResolvedValue(null)
    const check = createUpdateCheck(fakeNotice(), {
      resolve: () => Promise.resolve('nightly'),
      apply: vi.fn().mockResolvedValue(undefined),
    })

    await expect(check.run()).resolves.toEqual({ kind: 'up-to-date', channel: 'nightly' })
    expect(check.lastOutcome()).toEqual({ kind: 'up-to-date', channel: 'nightly' })
    expect(check.channel()).toBe('nightly')
  })

  it('defaults the channel to stable where no bridge exists', async () => {
    checkForUpdate.mockResolvedValue(null)
    const check = createUpdateCheck(fakeNotice())

    await check.run()

    expect(check.channel()).toBe('stable')
    expect(check.lastOutcome()).toEqual({ kind: 'up-to-date', channel: 'stable' })
  })

  it('resolves available with the version it found', async () => {
    checkForUpdate.mockResolvedValue({ Version: '0.7.0', NotesURL: NOTES_URL })
    const check = createUpdateCheck(fakeNotice())

    await expect(check.run()).resolves.toEqual({
      kind: 'available',
      version: '0.7.0',
      notesUrl: NOTES_URL,
    })
    expect(check.lastOutcome()).toEqual({
      kind: 'available',
      version: '0.7.0',
      notesUrl: NOTES_URL,
    })
  })

  it('resolves null on failure and leaves the previous outcome standing', async () => {
    checkForUpdate.mockResolvedValue(null)
    const check = createUpdateCheck(fakeNotice())
    await check.run()
    expect(check.lastOutcome()?.kind).toBe('up-to-date')

    checkForUpdate.mockRejectedValue(new Error('offline'))
    await expect(check.run()).resolves.toBeNull()
    // The last thing that SUCCEEDED is still what the page says; the failure
    // itself is the error accessor's to own, with its cause.
    expect(check.lastOutcome()?.kind).toBe('up-to-date')
    expect(check.error()).toBe('offline')
  })

  it('keeps the channel readable after the check that applied it', async () => {
    checkForUpdate.mockResolvedValue(null)
    const check = createUpdateCheck(fakeNotice(), {
      resolve: () => Promise.resolve('nightly'),
      apply: vi.fn().mockResolvedValue(undefined),
    })
    await check.run()
    checkForUpdate.mockRejectedValue(new Error('offline'))
    await check.run()
    expect(check.channel()).toBe('nightly')
  })
})

describe('createUpdateCheck with a channel bridge (nocx-1ebrs.35.1)', () => {
  it('applies the stored channel before checking, so the check fetches what the store names', async () => {
    checkForUpdate.mockResolvedValue(null)
    const apply = vi.fn<(channel: string) => Promise<void>>().mockResolvedValue(undefined)
    const notice = fakeNotice()
    const check = createUpdateCheck(notice, {
      resolve: () => Promise.resolve('nightly'),
      apply,
    })

    await check.run()

    expect(apply).toHaveBeenCalledWith('nightly')
    expect(checkForUpdate).toHaveBeenCalled()
    expect(check.error()).toBeNull()
  })

  it('surfaces a channel that could not be applied instead of checking the wrong manifest', async () => {
    const apply = vi
      .fn<(channel: string) => Promise<void>>()
      .mockRejectedValue(new Error('the updater is not available in this window'))
    const notice = fakeNotice()
    const check = createUpdateCheck(notice, {
      resolve: () => Promise.resolve('nightly'),
      apply,
    })

    await check.run()

    // Not checked at all: a check against the previous channel would make
    // the stored setting decorative — the exact failure the bead names.
    expect(checkForUpdate).not.toHaveBeenCalled()
    expect(check.error()).toBe('update channel: the updater is not available in this window')
    expect(logWarn).toHaveBeenCalled()
    expect(notice.showAvailable).not.toHaveBeenCalled()
  })

  it('re-resolves the channel on every run, so a switch reaches the next check', async () => {
    checkForUpdate.mockResolvedValue(null)
    const apply = vi.fn<(channel: string) => Promise<void>>().mockResolvedValue(undefined)
    const current = 'stable'
    const values = ['stable', 'nightly', 'nightly']
    let i = 0
    const check = createUpdateCheck(fakeNotice(), {
      resolve: () => {
        const v = values[Math.min(i, values.length - 1)]
        i++
        return Promise.resolve(v)
      },
      apply,
    })

    await check.run()
    await check.run()
    await check.run()

    expect(apply).toHaveBeenNthCalledWith(1, 'stable')
    expect(apply).toHaveBeenNthCalledWith(2, 'nightly')
    expect(apply).toHaveBeenNthCalledWith(3, 'nightly')
    expect(current).toBe('stable')
  })

  it('serializes a second request behind the one in flight, and drops the superseded answer (review, nocx-vh2hr.1.35)', async () => {
    // A request arriving while a check is in flight asks about a world that
    // may have moved — a channel switched, a manual check pressed. It runs
    // AFTER this one, and the older answer never reaches the interface, so no
    // "no update" can overwrite an offer the person can still see.
    let resolveFirst: ((value: unknown) => void) | undefined
    checkForUpdate.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveFirst = resolve
        }),
    )
    const notice = fakeNotice()
    const check = createUpdateCheck(notice)

    const first = check.run()
    const second = check.run()
    expect(checkForUpdate).toHaveBeenCalledTimes(1)

    // The first answer carries an offer, and it is the one that gets dropped.
    resolveFirst?.({
      Version: '0.9.0',
      NotesURL: NOTES_URL,
      Channel: 'stable',
      Commit: '',
      BuiltAt: '',
      BuildNumber: '',
      OfferID: 'stale-offer',
      HelperProtocolImpact: 'matches',
    })
    checkForUpdate.mockResolvedValueOnce(null)
    await Promise.all([first, second])

    expect(checkForUpdate).toHaveBeenCalledTimes(2)
    expect(notice.showAvailable).not.toHaveBeenCalled()
    expect(check.lastOutcome()).toEqual({ kind: 'up-to-date', channel: 'stable' })

    // And the next request is its own check again.
    checkForUpdate.mockResolvedValue(null)
    await check.run()
    expect(checkForUpdate).toHaveBeenCalledTimes(3)
  })

  it('runs the check a channel switch asks for after the one in flight, and the stale answer clears nothing', async () => {
    // stable -> nightly while the stable answer is still on its way. The
    // observer's request used to join the check it can no longer speak for,
    // and the late `up-to-date` for the channel the person LEFT took the
    // indicator away (review, major 3).
    let resolveStable: ((value: unknown) => void) | undefined
    const store = { channel: 'stable' }
    const apply = vi.fn<(channel: string) => Promise<void>>().mockImplementation((next) => {
      store.channel = next
      return Promise.resolve()
    })
    const notice = fakeNotice()
    const check = createUpdateCheck(
      notice,
      createUpdateChannelBridge({ stored: () => Promise.resolve(store.channel), apply }),
    )

    checkForUpdate.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveStable = resolve
        }),
    )
    checkForUpdate.mockResolvedValueOnce({
      Version: '0.10.1',
      NotesURL: NOTES_URL,
      Channel: 'nightly',
      Commit: '',
      BuiltAt: '',
      BuildNumber: '202612090815',
      OfferID: 'nightly-offer',
      HelperProtocolImpact: 'matches',
    })

    const stable = check.run()
    await vi.waitFor(() => expect(checkForUpdate).toHaveBeenCalledTimes(1))

    // The person switches the channel in Settings while the stable answer is
    // still in flight; the settings observer asks for a check.
    store.channel = 'nightly'
    const nightly = check.run()

    // The stable answer lands now. It is about a channel nobody asks for any
    // more, so it must not clear an offer or record an outcome.
    resolveStable?.(null)
    await Promise.all([stable, nightly])

    expect(apply).toHaveBeenNthCalledWith(1, 'stable')
    expect(apply).toHaveBeenNthCalledWith(2, 'nightly')
    expect(notice.clearAvailable).not.toHaveBeenCalled()
    expect(notice.showAvailable).toHaveBeenCalledTimes(1)
    expect(check.lastOutcome()?.kind).toBe('available')
    expect(check.channel()).toBe('nightly')
  })
})
