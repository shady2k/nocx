// The store's refusals and its one fold (design §5.6, ADR-ba6xet1b).
//
// A surface may not draw an observation the backend could not have sent, nor
// one a later observation has already overtaken. Both rules are cheap and both
// are the difference between a stale belief and a truthful one, so each has a
// test that would pass a permissive implementation nowhere.

import { describe, expect, it, vi } from 'vitest'

import type { PaneConnection } from '../generated/pane.connection'
import {
  ConnectionStore,
  parsePaneConnection,
  reconnectAsksFirst,
  type ConnectionSource,
} from './connection-store'

type Handler = (params: unknown) => void

/** A dispatcher-shaped recorder: the test delivers a notification the way the
 *  socket would, through the subscription the store made. */
function source(): ConnectionSource & { deliver(method: string, params: unknown): void } {
  const handlers = new Map<string, Handler[]>()
  return {
    subscribe(method, handler) {
      const list = handlers.get(method) ?? []
      list.push(handler)
      handlers.set(method, list)
      return () => {
        handlers.set(
          method,
          (handlers.get(method) ?? []).filter((h) => h !== handler),
        )
      }
    },
    deliver(method, params) {
      for (const handler of handlers.get(method) ?? []) handler(params)
    },
  }
}

function observation(over: Partial<PaneConnection> = {}): PaneConnection {
  return {
    paneId: 'pane-1',
    connectionId: 'conn-1',
    connectionEpoch: 1,
    generation: 1,
    instanceId: 'instance-1',
    helper: { state: 'starting', action: 'none' },
    transport: { state: 'opening', stage: 'tcp', stateMs: 1200 },
    attempt: { shown: 'none', candidate: 'none', reason: '' },
    observedAt: '2026-11-14T00:00:00Z',
    ...over,
  }
}

describe('backend restart session end', () => {
  it('offers an ordinary open only for the authoritative restart exit, cleared by a new bind', () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1')
    wire.deliver('pane.connection', observation({ connectionEpoch: 90, generation: 9 }))
    expect(store.restartEnded()).toBe(false)
    store.sessionEnded({ cause: 'interrupted' })
    expect(store.restartEnded()).toBe(false)
    store.sessionEnded({ cause: 'backend-restarted' })
    expect(store.condition()).toBe('lost')
    expect(store.restartEnded()).toBe(true)
    expect(store.offer()).toBeNull()
    store.beginOpen()
    expect(store.restartEnded()).toBe(false)
    wire.deliver('pane.connection', observation({ instanceId: 'new-backend' }))
    expect(store.current()?.observation.instanceId).toBe('new-backend')
    store.dispose()
  })
})

describe('replacement open notifications', () => {
  it('delivers only current replacement opens, independently of session observations', () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1', () => 'instance-1')
    const opened = vi.fn<(fact: { generation: number }) => void>()
    store.onOpened(opened)
    const replacement = (generation: number) => ({
      paneId: 'pane-1',
      generation,
      open: { sessionId: `session-${generation}`, instanceId: 'instance-1', sessionEpoch: 1 },
    })
    wire.deliver('pane.connection', observation({ generation: 2 }))
    wire.deliver('pane.opened', replacement(1))
    expect(opened).not.toHaveBeenCalled()
    wire.deliver('pane.opened', replacement(2))
    wire.deliver('pane.opened', replacement(3))
    wire.deliver('pane.opened', replacement(2))
    wire.deliver('pane.opened', replacement(3))
    expect(opened.mock.calls.map(([fact]) => fact.generation)).toEqual([2, 3])
    wire.deliver('pane.opened', { ...replacement(4), paneId: 'another-pane' })
    wire.deliver('pane.opened', {
      ...replacement(4),
      open: { ...replacement(4).open, instanceId: 'old' },
    })
    wire.deliver(
      'pane.connection',
      observation({
        generation: 2,
        connectionEpoch: 99,
        transport: { state: 'ended', cause: 'lost-link', stateMs: 0 },
      }),
    )
    expect(store.current()?.observation.transport.state).toBe('opening')
    expect(opened).toHaveBeenCalledTimes(2)
    store.dispose()
  })
})

describe('parsePaneConnection', () => {
  it('accepts a remote bridge only for an identified session', () => {
    const current = observation({ sessionId: 'remote-session', remoteBridge: true })
    expect(parsePaneConnection(current)?.remoteBridge).toBe(true)
    expect(parsePaneConnection({ ...current, sessionId: undefined })).toBeNull()
    expect(parsePaneConnection({ ...current, remoteBridge: false })).toBeNull()
  })

  it('accepts every state branch the contract declares', () => {
    const branches: PaneConnection['transport'][] = [
      { state: 'opening', stage: 'shell', stateMs: 1 },
      { state: 'waiting_person', person: 'host-key', stateMs: 1 },
      { state: 'connected', stateMs: 1, plainShells: 0 },
      { state: 'stalled', stateMs: 1, plainShells: 1, lookAnsweredAt: '2026-11-14T00:00:00Z' },
      { state: 'reconnecting', attempt: 3, stateMs: 1 },
      { state: 'failed', cause: 'no-auth-method', stateMs: 1 },
      // This machine's own trust store, not the host's answer: the renderer
      // must keep an observation that says so instead of dropping the whole
      // frame and leaving the head on "Connecting".
      { state: 'failed', cause: 'known-hosts-invalid', stateMs: 1 },
      {
        state: 'failed',
        cause: 'known-hosts-invalid',
        knownHosts: { path: '/home/dev/.ssh/known_hosts', line: 7 },
        stateMs: 1,
      },
      {
        state: 'failed',
        cause: 'known-hosts-invalid',
        knownHosts: { path: '/home/dev/.ssh/known_hosts' },
        stateMs: 1,
      },
      { state: 'ended', cause: 'silence', stateMs: 1 },
      { state: 'plain', stateMs: 1, reason: 'identity-agent' },
      // A RESTORED PROCESS WITH NO RECORDED CAUSE (nocx-btsii). Dropping this
      // frame would leave the head on "Connecting" over a shell that is
      // signed in and drawing, which is the defect the field's absence must
      // not recreate.
      { state: 'plain', stateMs: 0 },
      // A LIVE SHELL WHOSE TRANSPORT NOBODY CONFIRMED (nocx-btsii).
      { state: 'unknown', stateMs: 0 },
    ]
    for (const transport of branches) {
      const helper =
        transport.state === 'plain'
          ? ({ state: 'unavailable', reason: 'plain-ssh', action: 'none' } as const)
          : transport.state === 'unknown'
            ? ({ state: 'unavailable', reason: 'transport-unverified', action: 'none' } as const)
            : ({ state: 'serving', action: 'none' } as const)
      expect(
        parsePaneConnection(observation({ transport, helper })),
        transport.state,
      ).not.toBeNull()
    }
  })

  it('accepts every helper branch the contract declares', () => {
    const branches: PaneConnection['helper'][] = [
      { state: 'starting', action: 'none' },
      { state: 'serving', action: 'none' },
      { state: 'paused', reason: 'connection', action: 'none' },
      { state: 'unavailable', reason: 'mode-raw', action: 'host-settings' },
      { state: 'unavailable', reason: 'mode-script', action: 'host-settings' },
      { state: 'unavailable', reason: 'helper-lost', action: 'refresh' },
      { state: 'unavailable', reason: 'helper-lost', action: 'none' },
      { state: 'unavailable', reason: 'consent-pending', action: 'none' },
      { state: 'unavailable', reason: 'install-failed', action: 'none' },
      { state: 'unavailable', reason: 'version-mismatch', action: 'none' },
      { state: 'unavailable', reason: 'connection', action: 'none' },
      { state: 'unavailable', reason: 'transport-unverified', action: 'none' },
    ]
    for (const helper of branches) {
      expect(parsePaneConnection(observation({ helper })), JSON.stringify(helper)).not.toBeNull()
    }
  })

  it('refuses a helper shape the contract could not have sent', () => {
    const bad: unknown[] = [
      { state: 'starting', action: 'none', reason: 'connection' },
      { state: 'serving', action: 'refresh' },
      { state: 'paused', reason: 'helper-lost', action: 'none' },
      { state: 'unavailable', action: 'none' },
      { state: 'unavailable', reason: 'mode-raw', action: 'none' },
      { state: 'unavailable', reason: 'install-failed', action: 'refresh' },
      { state: 'unavailable', reason: 'no-such-reason', action: 'none' },
      { action: 'none' },
      undefined,
    ]
    for (const helper of bad) {
      expect(parsePaneConnection({ ...observation(), helper }), JSON.stringify(helper)).toBeNull()
    }
  })

  it('admits a connected transport whose shell failed with its retry offer', () => {
    const value = observation({
      transport: { state: 'connected', stateMs: 10, plainShells: 0 },
      shellFailure: { code: -32603, sequence: 1, message: 'no builtin', retryable: false },
      reconnect: { endsShells: 0 },
    })
    expect(parsePaneConnection(value)).not.toBeNull()
  })

  // The open order's press (design §5.2, nocx-oalo1.8.4): the connection is
  // healthy AND the pane's own shell is the one the press ends. Two conditions
  // make that shape itself, and each one alone is refused below.
  it('admits the new-shell offer a proved candidate behind a plain shell carries', () => {
    const value = observation({
      transport: { state: 'connected', stateMs: 10, plainShells: 1 },
      attempt: { shown: 'plain', candidate: 'ready', reason: '' },
      reconnect: { endsShells: 1 },
    })
    expect(parsePaneConnection(value)).not.toBeNull()
  })

  it('refuses a shape the contract could not have sent', () => {
    const bad = [
      // A stage on a connected connection, a cause on an opening one.
      observation({
        transport: { state: 'connected', stateMs: 1, plainShells: 0, stage: 'tcp' } as never,
      }),
      observation({
        transport: { state: 'opening', stage: 'tcp', stateMs: 1, cause: 'released' } as never,
      }),
      // knownHosts is only admitted on known-hosts-invalid with a non-empty path and 1-based line.
      observation({
        transport: {
          state: 'failed',
          cause: 'auth-rejected',
          knownHosts: { path: '/home/dev/.ssh/known_hosts', line: 2 },
          stateMs: 1,
        } as never,
      }),
      observation({
        transport: {
          state: 'failed',
          cause: 'known-hosts-invalid',
          knownHosts: { path: '/home/dev/.ssh/known_hosts', line: 0 },
          stateMs: 1,
        } as never,
      }),
      observation({
        transport: {
          state: 'failed',
          cause: 'known-hosts-invalid',
          knownHosts: { path: '' },
          stateMs: 1,
        } as never,
      }),
      // A state nobody wrote a branch for.
      observation({ transport: { state: 'half-open', stateMs: 1 } as never }),
      // Fields with no branch of their own.
      observation({ connectionEpoch: 0 }),
      observation({ observedAt: 'not a time' }),
      observation({ attempt: { shown: 'typed', candidate: 'none', reason: '' } as never }),
      observation({ reconnect: { endsShells: -1 } }),
      // The cross-field rules: a shell-only retry that would end shells, a
      // failure without an offer, and a failed shell carrying a session id.
      observation({
        transport: { state: 'connected', stateMs: 1, plainShells: 1 },
        shellFailure: { code: 1, sequence: 1, message: 'x', retryable: false },
        reconnect: { endsShells: 2 },
      }),
      observation({
        transport: { state: 'connected', stateMs: 1, plainShells: 1 },
        shellFailure: { code: 1, sequence: 1, message: 'x', retryable: false },
      }),
      observation({
        transport: { state: 'connected', stateMs: 1, plainShells: 0 },
        sessionId: 's',
        shellFailure: { code: 1, sequence: 1, message: 'x', retryable: false },
        reconnect: { endsShells: 0 },
      }),
      // An unknown extra key: additionalProperties is false in the schema.
      { ...observation(), extra: true },
      // The new-shell offer needs BOTH halves of its shape: a connected
      // observation with a non-zero offer and no proved candidate behind a
      // plain shell is not a shape the backend can produce.
      observation({
        transport: { state: 'connected', stateMs: 1, plainShells: 1 },
        reconnect: { endsShells: 1 },
      }),
      observation({
        transport: { state: 'connected', stateMs: 1, plainShells: 1 },
        attempt: { shown: 'plain', candidate: 'trying', reason: '' },
        reconnect: { endsShells: 1 },
      }),
      observation({
        transport: { state: 'connected', stateMs: 1, plainShells: 1 },
        attempt: { shown: 'plain', candidate: 'ready', reason: '' },
        reconnect: { endsShells: 0 },
      }),
    ]
    for (const value of bad) expect(parsePaneConnection(value)).toBeNull()
  })
})

describe('ConnectionStore', () => {
  it('applies the newer observation and refuses an older one', () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1')
    const seen = vi.fn()
    store.onChange(seen)

    wire.deliver('pane.connection', observation({ connectionEpoch: 2 }))
    expect(store.current()?.observation.connectionEpoch).toBe(2)

    wire.deliver('pane.connection', observation({ connectionEpoch: 1 }))
    expect(store.current()?.observation.connectionEpoch).toBe(2)
    expect(seen).toHaveBeenCalledTimes(1)
    store.dispose()
  })

  it("compares against the client's identity and resets when the backend changes", () => {
    const wire = source()
    let backend: string | null = 'instance-1'
    const store = new ConnectionStore(wire, 'pane-1', () => backend)

    wire.deliver('pane.connection', observation({ paneId: 'pane-2' }))
    expect(store.current()).toBeNull()

    wire.deliver('pane.connection', observation({ connectionEpoch: 2 }))
    // A stale observation from another backend is refused even though its
    // epoch is higher: epochs belong to a backend, not to the pane.
    wire.deliver('pane.connection', observation({ connectionEpoch: 3, instanceId: 'instance-2' }))
    expect(store.current()?.observation.connectionEpoch).toBe(2)

    // The client learns it is talking to a replacement backend: the epoch
    // counter belongs to the old one, so the replacement's epoch 1 is applied.
    backend = 'instance-2'
    wire.deliver('pane.connection', observation({ connectionEpoch: 1, instanceId: 'instance-2' }))
    expect(store.current()?.observation.instanceId).toBe('instance-2')
    expect(store.current()?.observation.connectionEpoch).toBe(1)
    store.dispose()
  })

  it('never pins an identity from the first observation', () => {
    const wire = source()
    // The client has not named a backend yet: a stale first observation must
    // be accepted (there is nothing to compare), and must not become the
    // identity a later one is refused against.
    let backend: string | null = null
    const store = new ConnectionStore(wire, 'pane-1', () => backend)
    wire.deliver('pane.connection', observation({ connectionEpoch: 9, instanceId: 'stale' }))
    expect(store.current()?.observation.connectionEpoch).toBe(9)

    // THE FIRST NAME RESETS THE ANONYMOUS COUNTER: this backend's epoch 1
    // must not be suppressed by an observation accepted before the client
    // knew which backend it was talking to.
    backend = 'instance-1'
    wire.deliver('pane.connection', observation({ connectionEpoch: 1, instanceId: 'instance-1' }))
    expect(store.current()?.observation.instanceId).toBe('instance-1')
    expect(store.current()?.observation.connectionEpoch).toBe(1)
    store.dispose()
  })

  it("reads the button from the backend's offer and nowhere else", () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1')
    wire.deliver('pane.connection', observation({ connectionEpoch: 4 }))
    expect(store.offer()).toBeNull()

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 5,
        transport: { state: 'failed', cause: 'auth-rejected', stateMs: 10 },
        reconnect: { endsShells: 2 },
      }),
    )
    expect(store.offer()).toEqual({ connectionEpoch: 5, endsShells: 2 })
    store.dispose()
  })

  it('does not turn a session exit into a connection verdict', () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1')
    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 1,
        sessionId: 'session-a',
        transport: { state: 'connected', stateMs: 100, plainShells: 1 },
      }),
    )
    expect(store.condition()).toBe('reachable')

    // The exit is the session's end; the connection's verdict is the next
    // pane.connection's to state.
    wire.deliver('exit', { sessionId: 'session-a', cause: 'interrupted' })
    expect(store.condition()).toBe('reachable')
    expect(store.current()?.observation.transport.state).toBe('connected')
    store.dispose()
  })

  it('keeps a connected transport with a shell failure and its shell-only offer', () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1')
    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        transport: { state: 'connected', stateMs: 500, plainShells: 0 },
        shellFailure: {
          code: -32603,
          sequence: 1,
          message: 'the shell could not start',
          retryable: false,
        },
        reconnect: { endsShells: 0 },
      }),
    )
    expect(store.current()?.observation.shellFailure?.message).toBe('the shell could not start')
    expect(store.offer()).toEqual({ connectionEpoch: 2, endsShells: 0 })
    expect(store.condition()).toBe('reachable')
    store.dispose()
  })

  it('stops listening when disposed', () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1')
    store.dispose()
    wire.deliver('pane.connection', observation())
    expect(store.current()).toBeNull()
  })
})

// Whether a press has to ask (nocx-oalo1.7.3, design §5.4). The rule is about
// the CONNECTION's own state and its plain-shell count, never about which pane
// pressed, so it is decided once here from every branch the contract admits.
describe('reconnectAsksFirst', () => {
  /** Each transport branch, spelled the way the contract spells it: the wire
   *  refuses a state carrying another state's fields, and this table is the
   *  whole set of branches. */
  const BRANCHES: Array<[string, PaneConnection['transport']]> = [
    ['opening', { state: 'opening', stage: 'tcp', stateMs: 10 }],
    ['waiting_person', { state: 'waiting_person', person: 'password', stateMs: 10 }],
    ['connected', { state: 'connected', stateMs: 10, plainShells: 1 }],
    ['stalled', { state: 'stalled', stateMs: 45_000, plainShells: 2 }],
    ['reconnecting', { state: 'reconnecting', attempt: 1, stateMs: 10 }],
    ['failed', { state: 'failed', cause: 'auth-rejected', stateMs: 10 }],
    ['ended', { state: 'ended', cause: 'lost-link', stateMs: 10 }],
    ['plain', { state: 'plain', stateMs: 10, reason: 'user-requested' }],
  ]

  /** The states whose head line already names what a press ends: the press is
   *  the answer there, and a dialog would ask a question already on screen. */
  const ALREADY_SAID = ['stalled', 'reconnecting', 'failed', 'ended']

  it('asks on every state whose line names no count, and never when nothing ends', () => {
    for (const [state, transport] of BRANCHES) {
      const asks = (endsShells: number): boolean =>
        reconnectAsksFirst({ ...observation(), transport, reconnect: { endsShells } })
      if (ALREADY_SAID.includes(state)) {
        expect(asks(2), `${state} with 2`).toBe(false)
      } else {
        expect(asks(2), `${state} with 2`).toBe(true)
      }
      // ZERO IS NOT A QUESTION: a connection carrying only helper-owned work
      // loses nothing, which is exactly what endsShells 0 says.
      expect(asks(0), `${state} with 0`).toBe(false)
    }
  })

  it('asks about nothing when the backend offers nothing', () => {
    expect(reconnectAsksFirst(null)).toBe(false)
    expect(reconnectAsksFirst(observation())).toBe(false)
  })

  it('reads the same observation the offer comes from', () => {
    const wire = source()
    const store = new ConnectionStore(wire, 'pane-1')
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 10, plainShells: 2 },
        attempt: { shown: 'plain', candidate: 'ready', reason: '' },
        reconnect: { endsShells: 2 },
      }),
    )
    expect(store.offer()).toEqual({ connectionEpoch: 1, endsShells: 2 })
    expect(store.offerAsksFirst()).toBe(true)

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        transport: { state: 'stalled', stateMs: 45_000, plainShells: 2 },
        reconnect: { endsShells: 2 },
      }),
    )
    expect(store.offerAsksFirst()).toBe(false)
    store.dispose()
  })
})
