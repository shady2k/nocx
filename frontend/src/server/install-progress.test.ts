// The routing rule of serverpanel.installProgress (ALX-3512).
//
// The surface test proves the panel mints an id per attempt and draws the bar;
// this test proves the OTHER half — what a frame does when it is not ours. It
// is the defect the review found, written as an assertion: two tabs share one
// socket, and a subscription that matched the method alone would draw the other
// tab's download.

import { describe, expect, it, vi } from 'vitest'
import { newInstallId, subscribeInstallProgress } from './install-progress'
import type { ServerpanelInstallProgress } from '../generated/serverpanel.installProgress'

/** A dispatcher-shaped source: it records the subscription and lets the test
 *  deliver frames the way the socket would. */
function fakeSource(): {
  subscribe: (method: string, handler: (params: unknown) => void) => () => void
  deliver: (params: unknown) => void
  unsubscribe: ReturnType<typeof vi.fn>
  methods: string[]
} {
  const handlers = new Set<(params: unknown) => void>()
  const unsubscribe = vi.fn()
  const methods: string[] = []
  return {
    subscribe(method, handler) {
      methods.push(method)
      handlers.add(handler)
      return () => {
        unsubscribe()
        handlers.delete(handler)
      }
    },
    deliver(params: unknown) {
      for (const handler of handlers) handler(params)
    },
    unsubscribe,
    methods,
  }
}

const progress = (installId: string, done = 1, total = 10): ServerpanelInstallProgress => ({
  installId,
  phase: 'downloading',
  done,
  total,
})

describe('subscribeInstallProgress', () => {
  it('delivers this attempt’s frames and nothing else on the socket', () => {
    const source = fakeSource()
    const mine = newInstallId()
    const theirs = newInstallId()
    const seen: ServerpanelInstallProgress[] = []

    subscribeInstallProgress(source, mine, (p) => seen.push(p))

    // The other tab's download arrives first — same socket, another request.
    source.deliver(progress(theirs, 4, 10))
    source.deliver(progress(mine, 6, 10))
    // And a frame from a cancelled attempt of this same tab, which a retry
    // would otherwise repaint the bar with.
    source.deliver(progress(theirs, 9, 10))

    expect(seen).toHaveLength(1)
    expect(seen[0].installId).toBe(mine)
    expect(seen[0].done).toBe(6)
  })

  it('subscribes to the notification by method, once', () => {
    const source = fakeSource()
    subscribeInstallProgress(source, newInstallId(), () => {})
    expect(source.methods).toEqual(['serverpanel.installProgress'])
  })

  it('drops a frame whose shape drifted, rather than handing halves of it on', () => {
    const source = fakeSource()
    const mine = newInstallId()
    const seen: ServerpanelInstallProgress[] = []
    subscribeInstallProgress(source, mine, (p) => seen.push(p))

    source.deliver(null)
    source.deliver({ ...progress(mine), phase: 'activating' })
    source.deliver({ ...progress(mine), done: '6' })
    source.deliver(progress(mine))

    expect(seen).toHaveLength(1)
  })

  it('stops delivering once unsubscribed', () => {
    const source = fakeSource()
    const mine = newInstallId()
    const seen: ServerpanelInstallProgress[] = []
    const stop = subscribeInstallProgress(source, mine, (p) => seen.push(p))

    stop()
    source.deliver(progress(mine))

    expect(source.unsubscribe).toHaveBeenCalledTimes(1)
    expect(seen).toHaveLength(0)
  })

  it('mints a UUIDv7, the shape the wire checks', () => {
    const id = newInstallId()
    expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    expect(newInstallId()).not.toBe(id)
  })
})
