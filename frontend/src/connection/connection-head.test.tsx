// @vitest-environment jsdom
//
// The head's sentences, its clock and its one button, per state branch of the
// generated contract type (design §5.8, task 5.5).
//
// The tests mount the REAL component over the REAL store, fed through a
// dispatcher-shaped recorder. A fixture built from the contract's own type is
// the point: a state branch the wire can send but the head cannot draw fails
// here, not in a person's window.

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { PaneConnection } from '../generated/pane.connection'
import { setActiveLocale } from '../i18n/locale-model'
import type { ConnectionSource } from './connection-store'
import { ConnectionStore } from './connection-store'
import { mountConnectionHead, type ConnectionHeadHandle } from './connection-head'

type Handler = (params: unknown) => void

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
    ...(over.transport?.state === 'connected' && over.shellFailure === undefined
      ? { sessionId: 'shell' }
      : {}),
    helper: { state: 'serving', action: 'none' },
    transport: { state: 'opening', stage: 'tcp', stateMs: 2000 },
    attempt: { shown: 'none', candidate: 'none', reason: '' },
    observedAt: '2026-11-14T00:00:00Z',
    ...over,
  }
}

let target: HTMLElement
let wire: ReturnType<typeof source>
let store: ConnectionStore
let head: ConnectionHeadHandle | null

interface MountOpts {
  onOpenPlain?: (paneId: string, connectionEpoch: number) => void
  onRefreshHelper?: (paneId: string, connectionEpoch: number) => void
  onHostSettings?: () => void
  profileId?: string | null
}

function mount(onReconnect = vi.fn(), opts: MountOpts = {}): void {
  wire = source()
  store = new ConnectionStore(wire, 'pane-1')
  target = document.createElement('div')
  document.body.appendChild(target)
  head = mountConnectionHead(target, {
    store,
    onReconnect,
    ...(opts.onOpenPlain === undefined ? {} : { onOpenPlain: opts.onOpenPlain }),
    onRefreshHelper: opts.onRefreshHelper ?? vi.fn(),
    onHostSettings: opts.onHostSettings ?? vi.fn(),
    profileId: opts.profileId === undefined ? 'profile-1' : opts.profileId,
  })
}

const line = (): string => target.querySelector('.ui-connection-head__text')?.textContent ?? ''

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-11-14T00:00:03Z'))
})

afterEach(() => {
  setActiveLocale('en')
  head?.dispose()
  head = null
  store.dispose()
  target.remove()
  document.body.replaceChildren()
  vi.useRealTimers()
})

describe('the connection head', () => {
  it('says it is connecting before the first observation, and never renders nothing', () => {
    mount()
    expect(target.querySelector('[data-testid="connection-head"]')).not.toBeNull()
    expect(line()).toBe('Connecting')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-state'),
    ).toBe('starting')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-stage'),
    ).toBeNull()
  })

  it('says a restored plain shell exists, with no cause and no spinner (nocx-btsii)', () => {
    // A RECORDED ROW WRITTEN BEFORE THE CAUSE WAS. The daemon's launch record
    // proves the process, nothing proves why it is the system's ssh, and the
    // head must draw the process rather than a dial that is not running. A
    // dangling separator is how a missing cause would look if it were pasted
    // in anyway.
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        helper: { state: 'unavailable', reason: 'plain-ssh', action: 'none' },
        transport: { state: 'plain', stateMs: 0 },
      }),
    )
    expect(line()).toBe('Plain SSH')
    expect(target.querySelector('.ui-spinner')).toBeNull()
  })

  it('says the transport of a live shell is not confirmed, and spins nothing (nocx-btsii)', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        sessionId: 'session-1',
        helper: { state: 'unavailable', reason: 'transport-unverified', action: 'none' },
        transport: { state: 'unknown', stateMs: 0 },
      }),
    )
    expect(line()).toBe('SSH state not confirmed')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-state'),
    ).toBe('unknown')
    expect(target.querySelector('.ui-spinner')).toBeNull()
  })

  it('offers Reconnect in the existing head when recovery of a live shell fails', () => {
    const onReconnect = vi.fn()
    mount(onReconnect)
    const helper = { state: 'unavailable', reason: 'transport-unverified', action: 'none' } as const
    wire.deliver(
      'pane.connection',
      observation({ helper, transport: { state: 'reconnecting', attempt: 1, stateMs: 0 } }),
    )
    expect(line()).toContain('Waiting for the server')
    expect(target.querySelector('button')).toBeNull()

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        sessionId: 'session-1',
        helper,
        transport: { state: 'failed', cause: 'readopt-bind', stateMs: 0 },
        reconnect: { endsShells: 0 },
      }),
    )
    expect(line()).toBe('Failed · could not restore the SSH connection')
    const button = target.querySelector<HTMLButtonElement>('button')
    expect(button?.textContent?.trim()).toBe('Reconnect')
    button?.click()
    expect(onReconnect).toHaveBeenCalledTimes(1)
  })

  it('names the stage and ticks the clock locally', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'opening', stage: 'ssh-version', stateMs: 2000 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('Connecting · 0:02 · waiting for the SSH answer')
    vi.advanceTimersByTime(3000)
    expect(line()).toBe('Connecting · 0:05 · waiting for the SSH answer')
  })

  it('formats long stalled waits as h:mm:ss via the shared UI Kit clock', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'stalled', stateMs: 5_230_900, plainShells: 0 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('No answer for 1:27:10')
  })

  it('says what a person is being asked for, with no clock running', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'waiting_person', person: 'key-signature', stateMs: 4000 },
      }),
    )
    expect(line()).toBe('Waiting for the key\u2019s signature; it may need a touch')
  })

  it('says nothing to sign in with in plain words (nocx-yfba)', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({ transport: { state: 'failed', cause: 'no-auth-method', stateMs: 10 } }),
    )
    expect(line()).toContain('nothing to sign in with')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-state'),
    ).toBe('failed')
  })

  it('names the file and line when known_hosts does not parse', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: {
          state: 'failed',
          cause: 'known-hosts-invalid',
          knownHosts: { path: '/home/dev/.ssh/known_hosts', line: 7 },
          stateMs: 10,
        },
      }),
    )
    expect(line()).toContain('known_hosts')
    expect(line()).toContain('/home/dev/.ssh/known_hosts')
    expect(line()).toContain('line 7')
    expect(line()).toContain('does not parse')
    expect(line()).not.toContain('host key changed')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-state'),
    ).toBe('failed')
  })

  it('distinguishes an unreadable known_hosts file (no line) from a parse error', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: {
          state: 'failed',
          cause: 'known-hosts-invalid',
          knownHosts: { path: '/home/dev/.ssh/known_hosts' },
          stateMs: 10,
        },
      }),
    )
    expect(line()).toContain('known_hosts')
    expect(line()).toContain('/home/dev/.ssh/known_hosts')
    expect(line()).toContain('cannot be read')
    expect(line()).not.toContain('does not parse')
    expect(line()).not.toContain('line ')
  })

  it('blames this machine\u2019s trust store even when knownHosts details are absent', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'failed', cause: 'known-hosts-invalid', stateMs: 10 },
      }),
    )
    expect(line()).toContain('known_hosts')
    expect(line()).toContain('cannot be read')
    expect(line()).not.toContain('host key changed')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-state'),
    ).toBe('failed')
  })

  it('shows Reconnect exactly when the observation carries the offer, and says what it ends', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'failed', cause: 'auth-rejected', stateMs: 10 },
        reconnect: { endsShells: 2 },
      }),
    )
    const button = target.querySelector('.ui-button')
    expect(button?.textContent).toBe('Reconnect')
    expect(button?.getAttribute('title')).toContain('2 shell(s)')
    // Said before the press, not after it: the offer names what it ends.
    expect(line()).toContain('ends 2 shell(s)')
  })

  it('shows no button when the backend offers none', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(target.querySelector('.ui-button')).toBeNull()
    expect(line()).toBe('Connected · 1.4s')
  })

  it('formats connected duration with the shared elapsed formatter across magnitudes', () => {
    mount()
    const observedAt = '2026-11-14T00:00:03Z'

    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 420, plainShells: 0 },
        observedAt,
      }),
    )
    expect(line()).toBe('Connected · 420ms')

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        transport: { state: 'connected', stateMs: 43 * 60_000 + 8_000, plainShells: 0 },
        observedAt,
      }),
    )
    expect(line()).toBe('Connected · 43m 8s')

    // 5230.9 s — the long-lived connection reported in ALX-2542 — reads as
    // hours and minutes like command blocks, never raw seconds.
    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 3,
        transport: { state: 'connected', stateMs: 5_230_900, plainShells: 0 },
        observedAt,
      }),
    )
    expect(line()).toBe('Connected · 1h 27m')
    expect(line()).not.toContain('5230')

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 4,
        transport: { state: 'connected', stateMs: 27 * 3_600_000, plainShells: 0 },
        observedAt,
      }),
    )
    expect(line()).toBe('Connected · 1d 3h')
  })

  it('ticks connected duration across unit boundaries locally', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 59_000, plainShells: 0 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('Connected · 59.0s')
    vi.advanceTimersByTime(1000)
    expect(line()).toBe('Connected · 1m 0s')
  })

  it('floors slight negative clock skew on connected observations to 0ms', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 0, plainShells: 0 },
        // 200 ms ahead of fake system time (00:00:03.000Z).
        observedAt: '2026-11-14T00:00:03.200Z',
      }),
    )
    expect(line()).toBe('Connected · 0ms')
  })

  it('localizes the connected duration units in Russian', () => {
    setActiveLocale('ru')
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 5_230_900, plainShells: 0 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('Подключено · 1 ч 27 мин')
  })

  it('says a healthy transport whose shell failed is not Connected, and offers the shell-only retry', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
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
    expect(line()).toBe('Shell failed · the shell could not start')
    const button = target.querySelector('.ui-button')
    expect(button?.textContent).toBe('Retry shell')
    expect(button?.getAttribute('title')).toBe('Open a new shell on this connection')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-shell-failure'),
    ).toBe('true')
  })

  // A WAIT IS NOT A FAILURE (design §5.4, C16). A helper whose inventory did
  // not answer says nothing about whether the shell is still there; the loop is
  // still trying, and a line reading "Shell failed" over a shell that may be
  // alive and accepting input is the product contradicting itself.
  it('says a refusal that is a wait as one, and keeps the retry beside it', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 500, plainShells: 0 },
        shellFailure: {
          code: -32000,
          sequence: 1,
          message: "the helper's inventory did not answer",
          retryable: true,
        },
        reconnect: { endsShells: 0 },
      }),
    )
    expect(line()).toBe("Waiting for the host to answer · the helper's inventory did not answer")
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-shell-failure'),
    ).toBe('true')
    const button = target.querySelector('.ui-button')
    expect(button?.textContent).toBe('Retry shell')
  })

  // DESIGN §5.2's failed(no-channel): the host refused every session channel,
  // so there is no shell — and the answer a person must read is the SERVER'S
  // refusal, with the one action that gets them a shell (nocx-oalo1.8.8).
  it('says the server refused every channel in its own words and offers the pane’s open again', () => {
    const onReconnect = vi.fn()
    mount(onReconnect)
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'failed', cause: 'no-channel', stateMs: 900 },
        attempt: {
          shown: 'none',
          candidate: 'failed',
          reason: 'no-channel: open failed: administratively prohibited',
        },
        reconnect: { endsShells: 0 },
      }),
    )
    expect(line()).toBe('Failed · no-channel: open failed: administratively prohibited')
    const header = target.querySelector('[data-testid="connection-head"]')
    expect(header?.getAttribute('data-state')).toBe('failed')
    const button = target.querySelector('.ui-button')
    expect(button?.textContent).toBe('Reconnect')
    ;(button as HTMLButtonElement | null)?.click()
    expect(onReconnect).toHaveBeenCalledTimes(1)
  })

  it('says the host record it could not remember in the same line, and marks the state a warning', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('Connected · 1.4s')
    head?.note('the host\u2019s method was not saved')
    // ONE LINE, STILL (design §5.8): the fact that matters about the host rides
    // the sentence the head already says, and the healthy tone becomes a
    // warning because there is something to act on.
    expect(line()).toBe('Connected · 1.4s \u00b7 the host\u2019s method was not saved')
    expect(target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-tone')).toBe(
      'warn',
    )
    head?.note(null)
    expect(line()).toBe('Connected · 1.4s')
  })

  it('says the helper is starting quietly, and shows no button for it', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
        helper: { state: 'starting', action: 'none' },
      }),
    )
    expect(line()).toBe('Connected · 1.4s · Preparing the nocx helper')
    expect(target.querySelector('.ui-button')).toBeNull()
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-helper'),
    ).toBe('starting')
  })

  // A FAILURE HAS ONE ANSWER (nocx-61bl1). The owner read
  // `Failed · the server rejected the sign-in · Preparing the nocx helper`:
  // the helper's state at that instant is a consequence of the failure, not a
  // second fact, and the last clause made the line claim the product was still
  // working on something it had just given up on.
  it('does not glue the helper’s state to a failed or ended line', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'failed', cause: 'auth-rejected', stateMs: 1200 },
        observedAt: '2026-11-14T00:00:03Z',
        helper: { state: 'starting', action: 'none' },
      }),
    )
    expect(line()).toBe('Failed · the server rejected the sign-in')
    // The axis is still drawn where it belongs — the head keeps its own
    // attribute so a surface that asks what the helper is doing can answer.
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-helper'),
    ).toBe('starting')

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        transport: { state: 'ended', cause: 'released', stateMs: 900 },
        observedAt: '2026-11-14T00:00:04Z',
        helper: { state: 'starting', action: 'none' },
      }),
    )
    expect(line()).toBe('Connection ended · the connection closed')
  })

  // AND NEITHER BESIDE A TRANSPORT THAT IS NOT CARRYING THE SHELL (ALX-3211).
  // The owner's screenshot, the morning after a sleep: the head said the server
  // was being waited for and, in the same line, that the connection was paused
  // because the helper was unreachable — the axis paraphrasing the very state
  // the transport had just named.
  it('does not glue the helper’s pause to a reconnecting or stalled line', () => {
    mount()
    const helper = { state: 'paused', reason: 'connection', action: 'none' } as const
    wire.deliver(
      'pane.connection',
      observation({
        helper,
        transport: { state: 'reconnecting', attempt: 4, stateMs: 2000 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toContain('Waiting for the server · attempt 4')
    expect(line()).not.toContain('The connection is paused')
    // The axis is still the head's own answer for a surface that asks it.
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-helper'),
    ).toBe('paused')

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        helper,
        transport: { state: 'stalled', stateMs: 31000, plainShells: 1 },
        observedAt: '2026-11-14T00:00:04Z',
      }),
    )
    expect(line()).toContain('No answer for')
    expect(line()).not.toContain('The connection is paused')
  })

  it('shows the retry cause until the connection recovers', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'reconnecting', attempt: 4, stateMs: 0, cause: 'lost-link' },
      }),
    )
    expect(line()).toContain('the connection was lost')

    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        sessionId: 'shell',
        transport: { state: 'connected', plainShells: 0, stateMs: 0 },
      }),
    )
    expect(line()).toContain('Connected')
    expect(line()).not.toContain('the connection was lost')
  })

  it('says nothing about the helper while the dial is still running', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        helper: { state: 'starting', action: 'none' },
        transport: { state: 'opening', stage: 'tcp', stateMs: 1200 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toContain('Connecting ·')
    expect(line()).not.toContain('Preparing the nocx helper')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-helper'),
    ).toBe('starting')
  })

  it('waits for the pane’s shell after SSH connects', () => {
    mount()
    const transport = { state: 'connected', stateMs: 1400, plainShells: 0 } as const
    const pending = observation({ transport })
    delete pending.sessionId
    wire.deliver('pane.connection', pending)
    expect(line()).toContain('Connecting')
    expect(line()).not.toContain('Connected')

    wire.deliver(
      'pane.connection',
      observation({ transport, connectionEpoch: 2, sessionId: 'shell' }),
    )
    expect(line()).toContain('Connected')
  })

  it('says nothing about a serving helper', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
        helper: { state: 'serving', action: 'none' },
      }),
    )
    expect(line()).toBe('Connected · 1.4s')
    expect(target.querySelector('.ui-button')).toBeNull()
  })

  // ── the open order (design §5.2, §5.8; nocx-oalo1.8.4) ────────────────
  //
  // A plain shell is shown while the integrated attempt is still racing. The
  // head says something about that race only when it has an answer: `trying`
  // is the shell the person already has, `ready` is taken with a NEW shell
  // (replacing the one they typed into is never quiet), and `failed` is the
  // one-line reason nothing was swapped in.
  it('says a plain shell whose candidate is still being tried is simply a shell', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        attempt: { shown: 'plain', candidate: 'trying', reason: '' },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('Connected · 1.4s')
    expect(target.querySelector('.ui-button')).toBeNull()
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-attempt'),
    ).toBe('plain:trying')
  })

  it('announces a proved shell behind the plain one, and the action is the new shell', () => {
    const onReconnect = vi.fn()
    mount(onReconnect)
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        attempt: { shown: 'plain', candidate: 'ready', reason: '' },
        reconnect: { endsShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('Connected · 1.4s · Blocks are ready')
    const header = target.querySelector<HTMLElement>('[data-testid="connection-head"]')
    expect(header?.getAttribute('data-tone')).toBe('ok')
    expect(header?.getAttribute('data-attempt')).toBe('plain:ready')
    const button = target.querySelector<HTMLButtonElement>('.ui-button')
    expect(button?.textContent).toBe('Switch to blocks')
    expect(button?.getAttribute('title')).toContain('plain shell')
    button?.click()
    expect(onReconnect).toHaveBeenCalledTimes(1)
  })

  it('keeps the plain shell and says in one line why blocks are not there', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        attempt: {
          shown: 'plain',
          candidate: 'failed',
          reason: 'the accepted domain was lost before prompt_ready',
        },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe(
      'Connected · 1.4s · Blocks unavailable · the accepted domain was lost before prompt_ready',
    )
    expect(target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-tone')).toBe(
      'warn',
    )
    expect(target.querySelector('.ui-button')).toBeNull()
  })

  it('paints an integrated shell as blocks, with no attempt suffix', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 0 },
        attempt: { shown: 'integrated', candidate: 'none', reason: '' },
        observedAt: '2026-11-14T00:00:03Z',
      }),
    )
    expect(line()).toBe('Connected · 1.4s')
    expect(
      target.querySelector('[data-testid="connection-head"]')?.getAttribute('data-attempt'),
    ).toBe('integrated:none')
  })

  it('offers Refresh for a helper that was serving and is gone, with the observation epoch', () => {
    const onRefreshHelper = vi.fn()
    mount(vi.fn(), { onRefreshHelper })
    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 7,
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
        helper: { state: 'unavailable', reason: 'helper-lost', action: 'refresh' },
      }),
    )
    expect(line()).toContain('The nocx helper stopped on this connection.')
    const button = target.querySelector<HTMLButtonElement>('.ui-button')!
    expect(button.textContent).toBe('Refresh')
    button.click()
    expect(onRefreshHelper).toHaveBeenCalledWith('pane-1', 7)
  })

  it('offers Host settings for a mode that keeps the helper away, and reaches the editor', () => {
    const onHostSettings = vi.fn()
    mount(vi.fn(), { onHostSettings })
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
        helper: { state: 'unavailable', reason: 'mode-script', action: 'host-settings' },
      }),
    )
    expect(line()).toContain('Script integration')
    expect(line()).not.toContain('mode-script')
    const button = target.querySelector<HTMLButtonElement>('.ui-button')!
    expect(button.textContent).toBe('Host settings')
    button.click()
    expect(onHostSettings).toHaveBeenCalledTimes(1)
  })

  it('an ad-hoc connection is told to save itself instead of being offered a settings door', () => {
    mount(vi.fn(), { profileId: '' })
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        observedAt: '2026-11-14T00:00:03Z',
        helper: { state: 'unavailable', reason: 'mode-raw', action: 'host-settings' },
      }),
    )
    expect(line()).toContain('Save this connection to change how nocx integrates')
    expect(target.querySelector('.ui-button')).toBeNull()
  })

  it('a failed install shows its sentence and no button (owner, 2026-11-16)', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 1400, plainShells: 1 },
        helper: { state: 'unavailable', reason: 'install-failed', action: 'none' },
      }),
    )
    expect(line()).toContain('could not be installed on this host')
    expect(target.querySelector('.ui-button')).toBeNull()
  })

  it('a transport offer outranks the axis action: one button in the line', () => {
    mount()
    wire.deliver(
      'pane.connection',
      observation({
        transport: { state: 'connected', stateMs: 500, plainShells: 0 },
        shellFailure: {
          code: -32603,
          sequence: 1,
          message: 'the shell could not start',
          retryable: false,
        },
        reconnect: { endsShells: 0 },
        helper: { state: 'unavailable', reason: 'mode-script', action: 'host-settings' },
      }),
    )
    const buttons = target.querySelectorAll('.ui-button')
    expect(buttons).toHaveLength(1)
    expect(buttons[0]?.textContent).toBe('Retry shell')
  })

  it('calls the press once and stays disabled until the next observation', () => {
    const onReconnect = vi.fn()
    mount(onReconnect)
    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 2,
        transport: { state: 'ended', cause: 'released', stateMs: 10 },
        reconnect: { endsShells: 0 },
      }),
    )
    const button = target.querySelector<HTMLButtonElement>('.ui-button')!
    button.click()
    button.click()
    expect(onReconnect).toHaveBeenCalledTimes(1)
    expect(button.disabled).toBe(true)
    wire.deliver(
      'pane.connection',
      observation({
        connectionEpoch: 3,
        transport: { state: 'reconnecting', attempt: 1, stateMs: 0 },
        reconnect: { endsShells: 0 },
      }),
    )
    expect(target.querySelector<HTMLButtonElement>('.ui-button')?.disabled).toBe(false)
  })
})

it('opens system SSH only on a failed head press and shows the process reason', () => {
  const openPlain = vi.fn()
  mount(vi.fn(), { onOpenPlain: openPlain })
  const button = () =>
    Array.from(target.querySelectorAll('button')).find((candidate) =>
      candidate.textContent?.includes('Open with plain ssh'),
    )
  expect(button()).toBeUndefined()
  wire.deliver(
    'pane.connection',
    observation({
      connectionEpoch: 8,
      transport: { state: 'failed', stateMs: 0, cause: 'auth-rejected' },
    }),
  )
  expect(openPlain).not.toHaveBeenCalled()
  expect(button()).toBeDefined()
  button()?.click()
  expect(openPlain).toHaveBeenCalledExactlyOnceWith('pane-1', 8)
  wire.deliver(
    'pane.connection',
    observation({
      generation: 2,
      connectionEpoch: 9,
      connectionId: 'plain-1',
      helper: { state: 'unavailable', reason: 'plain-ssh', action: 'none' },
      transport: { state: 'plain', stateMs: 0, reason: 'user-requested' },
    }),
  )
  expect(button()).toBeUndefined()
  expect(line()).toBe('Plain SSH · Opened on request')
})

it('shows when more than one saved connection matches the pane address', () => {
  mount()
  wire.deliver(
    'pane.connection',
    observation({
      transport: { state: 'connected', stateMs: 0, plainShells: 1 },
      attempt: { shown: 'none', candidate: 'none', reason: '', profileMatchAmbiguous: true },
    }),
  )
  expect(line()).toContain('Multiple saved connections match. Using OpenSSH settings.')
})
