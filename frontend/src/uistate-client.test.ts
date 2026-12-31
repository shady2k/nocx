// uistate-client — the renderer's end of the UI-state document (ADR-0048).
//
// Two things are worth testing here and nothing else is: that a caller who
// knows only one field does not wipe the others, and that the mirror learns
// what the backend actually stored rather than what it was sent.
import { describe, expect, it, vi } from 'vitest'
import { UIStateClient } from './uistate-client'
import type { Dispatcher } from './dispatcher'

/** A dispatcher double: records every call and answers from a queue. */
function fakeDispatcher(answers: unknown[]): {
  dispatcher: Dispatcher
  calls: { method: string; params: unknown }[]
} {
  const calls: { method: string; params: unknown }[] = []
  const call = vi.fn((method: string, params: unknown) => {
    calls.push({ method, params })
    const next = answers.shift()
    if (next instanceof Error) return Promise.reject(next)
    return Promise.resolve(next)
  })
  return { dispatcher: { call } as unknown as Dispatcher, calls }
}

// The document as the backend holds it, in the shape the contract declares: the
// sidebar carries its WIDTH and nothing else (ADR-x7cvh8e1), and the rail's
// arrangement is part of the same value (nocx-zs789). A fixture written from an
// older interface is how a field the renderer reads goes missing without a test
// noticing, so this is the schema's shape, not a convenient one.
const STORED = {
  sidebar: { width: 320 },
  activeTab: 'pane-7',
  rail: { items: [{ id: 'services', visible: true }] },
}

describe('UIStateClient', () => {
  it('loads the document and exposes it synchronously afterwards', async () => {
    const { dispatcher, calls } = fakeDispatcher([STORED])
    const client = new UIStateClient(dispatcher)

    const loaded = await client.load()

    expect(calls[0]?.method).toBe('uistate.get')
    expect(loaded).toEqual(STORED)
    // Synchronous, because the composition root hands it to components that
    // mount before any further round trip.
    expect(client.state.sidebar.width).toBe(320)
  })

  it('falls back to working defaults when the document cannot be read', async () => {
    // An unreachable backend costs the user their layout, never their launch:
    // load() resolves with defaults rather than rejecting into bootstrap.
    const { dispatcher } = fakeDispatcher([new Error('not connected')])
    const client = new UIStateClient(dispatcher)

    const loaded = await client.load()

    expect(loaded.sidebar.width).toBe(304)
    expect(loaded.activeTab).toBe('')
  })

  it('a caller that knows one field does not wipe the others', async () => {
    // The drag knows the width and nothing else. uistate.set takes the whole
    // value, so the merge has to happen somewhere — here, against the last
    // state the backend confirmed.
    const { dispatcher, calls } = fakeDispatcher([STORED, STORED])
    const client = new UIStateClient(dispatcher)
    await client.load()

    await client.save({ sidebar: { width: 400 } })

    expect(calls[1]?.method).toBe('uistate.set')
    expect(calls[1]?.params).toEqual({
      sidebar: { width: 400 },
      activeTab: 'pane-7',
      rail: { items: [{ id: 'services', visible: true }] },
    })
  })

  it('and a rail change keeps the sidebar and the tab in front', async () => {
    // The other direction of the same rule: a pin knows where modules go and
    // nothing about the width, and the document is sent whole.
    const { dispatcher, calls } = fakeDispatcher([STORED, STORED])
    const client = new UIStateClient(dispatcher)
    await client.load()

    await client.save({ rail: { items: [{ id: 'logs', visible: false }] } })

    expect(calls[1]?.params).toEqual({
      sidebar: { width: 320 },
      activeTab: 'pane-7',
      rail: { items: [{ id: 'logs', visible: false }] },
    })
  })

  it('the mirror takes the STORED value, not the sent one', async () => {
    // The backend clamps the width. A client that kept what it sent would
    // hold a number nobody will ever read back — the exact defect the
    // contracts directory exists to prevent.
    const clamped = { sidebar: { width: 640 }, activeTab: '', rail: { items: [] } }
    const { dispatcher } = fakeDispatcher([clamped])
    const client = new UIStateClient(dispatcher)

    const stored = await client.save({ sidebar: { width: 99999 } })

    expect(stored.sidebar.width).toBe(640)
    expect(client.state.sidebar.width).toBe(640)
  })

  it('a failed write rejects, so a caller that wants to warn can', async () => {
    const { dispatcher } = fakeDispatcher([new Error('refused')])
    const client = new UIStateClient(dispatcher)

    await expect(client.save({ activeTab: 'pane-1' })).rejects.toThrow('refused')
    // And the mirror is unchanged: nothing was stored, so nothing is claimed.
    expect(client.state.activeTab).toBe('')
  })

  it('serializes concurrent activeTab writes so an older save never overwrites a newer one', async () => {
    let resolveFirst!: (value: unknown) => void
    let resolveSecond!: (value: unknown) => void
    const calls: { method: string; params: unknown }[] = []
    const call = vi.fn((method: string, params: unknown) => {
      calls.push({ method, params })
      if (calls.length === 1) {
        return new Promise((resolve) => {
          resolveFirst = resolve
        })
      }
      return new Promise((resolve) => {
        resolveSecond = resolve
      })
    })
    const client = new UIStateClient({ call } as unknown as Dispatcher)

    const first = client.save({ activeTab: 'pane-1' })
    const second = client.save({ activeTab: 'pane-2' })

    // Let the first write dispatch; the second must wait for it to settle.
    await Promise.resolve()
    expect(calls).toHaveLength(1)
    expect(calls[0]?.params).toEqual({
      sidebar: { width: 304 },
      activeTab: 'pane-1',
      rail: { items: [] },
    })

    resolveFirst({ sidebar: { width: 304 }, activeTab: 'pane-1', rail: { items: [] } })
    await first
    // Let the queued second write dispatch.
    await Promise.resolve()
    expect(calls).toHaveLength(2)
    expect(calls[1]?.params).toEqual({
      sidebar: { width: 304 },
      activeTab: 'pane-2',
      rail: { items: [] },
    })

    resolveSecond({ sidebar: { width: 304 }, activeTab: 'pane-2', rail: { items: [] } })
    await second
    expect(client.state.activeTab).toBe('pane-2')
  })

  it('merges a queued partial patch onto the preceding save result', async () => {
    let resolveFirst!: (value: unknown) => void
    let resolveSecond!: (value: unknown) => void
    const calls: { method: string; params: unknown }[] = []
    const call = vi.fn((method: string, params: unknown) => {
      calls.push({ method, params })
      if (calls.length === 1) {
        return new Promise((resolve) => {
          resolveFirst = resolve
        })
      }
      return new Promise((resolve) => {
        resolveSecond = resolve
      })
    })
    const client = new UIStateClient({ call } as unknown as Dispatcher)

    const first = client.save({ activeTab: 'pane-2' })
    const second = client.save({ sidebar: { width: 400 } })

    await Promise.resolve()
    expect(calls).toHaveLength(1)

    resolveFirst({ sidebar: { width: 240 }, activeTab: 'pane-2', rail: { items: [] } })
    await first
    await Promise.resolve()
    expect(calls).toHaveLength(2)
    expect(calls[1]?.params).toEqual({
      sidebar: { width: 400 },
      activeTab: 'pane-2',
      rail: { items: [] },
    })

    resolveSecond({ sidebar: { width: 400 }, activeTab: 'pane-2', rail: { items: [] } })
    await second
    expect(client.state).toEqual({
      sidebar: { width: 400 },
      activeTab: 'pane-2',
      rail: { items: [] },
    })
  })

  it('keeps processing later saves after one write rejects', async () => {
    const { dispatcher, calls } = fakeDispatcher([
      new Error('transient failure'),
      { sidebar: { width: 240 }, activeTab: 'pane-2', rail: { items: [] } },
    ])
    const client = new UIStateClient(dispatcher)

    const first = client.save({ activeTab: 'pane-1' })
    const second = client.save({ activeTab: 'pane-2' })

    await expect(first).rejects.toThrow('transient failure')
    await expect(second).resolves.toEqual({
      sidebar: { width: 240 },
      activeTab: 'pane-2',
      rail: { items: [] },
    })
    expect(calls).toHaveLength(2)
    expect(client.state.activeTab).toBe('pane-2')
  })
})
