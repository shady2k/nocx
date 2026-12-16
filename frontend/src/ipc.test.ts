import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import { Dispatcher, RpcError } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import { ConnectionClient } from './connection/connection-client'
import { isProvenSessionAbsence } from './connection/session-claim'
import { SessionHandle, WSClient, type SessionIntentKind, type SessionRecovery } from './ipc'
import {
  FRAME_HEADER_SIZE,
  FRAME_VERSION,
  MSG_TYPE_DATA,
  MSG_TYPE_METADATA,
  encodeFrame,
} from './frame'
import { MockWebSocket } from './test-support/panes-fixtures'
import type { SessionEffect } from './generated/session.effect'
import type { SessionIntegrationChanged } from './generated/session.integrationChanged'

// Must match the un-exported constants in ipc.ts.
const ACK_INTERVAL_MS = 100

const SID = '0123456789abcdef0011223344556677'
const OTHER_SID = 'ffffffffffffffffffffffffffffffff'
const OPEN_IDENTITY = { instanceId: 'fedcba9876543210fedcba9876543210', sessionEpoch: 1 }
// A DIFFERENT backend instance: the one a coordinator that REPLACED the one
// this client opened against mints, and therefore what a session it re-adopted
// is held under (nocx-xn63t.6.33). Equal to no other id here on purpose — a
// test that reused OPEN_IDENTITY could not tell a re-claim from a stale one.
const READOPTED_INSTANCE = '0123456789abcdeffedcba9876543210'
// The geometry the helpers below open at. Named because the reconnect
// assertions read it back: an attach carries the size this client last
// reported, and with no resize in between that is still the opening one.
const OPEN_COLS = 80
const OPEN_ROWS = 24

/** Let the promise chain that answers one intent reach its next step: the
 *  handle's own re-seating and re-presentation happen in microtasks after the
 *  socket delivered the answer, and a test that asserted the socket without
 *  flushing them would be reading the wire before the client wrote to it. */
async function flushMicrotasks(): Promise<void> {
  await Promise.resolve()
  await Promise.resolve()
  await Promise.resolve()
}

function socket(): MockWebSocket {
  const ws = MockWebSocket.last
  if (!ws) throw new Error('no WebSocket was constructed')
  return ws
}

function mockDispatcher(port = 9876, host = '127.0.0.1'): Dispatcher {
  return new Dispatcher(fixedEndpoint(port, host))
}

async function connectedSession(): Promise<{
  client: WSClient
  session: SessionHandle
  ws: MockWebSocket
}> {
  const client = new WSClient(mockDispatcher())
  client.start()
  await Promise.resolve()
  socket().serverAccepts()

  const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
  const openID = socket().requests()[0].id
  // accessEpoch is the epoch the open ack seats on the handle: the number
  // every intent from this pane presents, read by the backend from the helper
  // that holds the pane (nocx-zg3k3.3.1).
  socket().deliverText({
    jsonrpc: '2.0',
    id: openID,
    result: { sessionId: SID, ...OPEN_IDENTITY, accessEpoch: 3 },
  })
  const session = await opening

  return { client, session, ws: socket() }
}

async function twoSessions(profileId?: string): Promise<{
  client: WSClient
  sessionA: SessionHandle
  sessionB: SessionHandle
  ws: MockWebSocket
}> {
  const client = new WSClient(mockDispatcher())
  client.start()
  await Promise.resolve()
  socket().serverAccepts()

  const size = { cols: 80, rows: 24, xpixel: 0, ypixel: 0 }
  const open = () =>
    profileId === undefined
      ? client.openSession(size)
      : new ConnectionClient(client).openProfile(size, profileId)
  const openingA = open()
  const reqsAfterA = socket().requests()
  const idA = reqsAfterA[reqsAfterA.length - 1].id
  socket().deliverText({ jsonrpc: '2.0', id: idA, result: { sessionId: SID, ...OPEN_IDENTITY } })
  const sessionA = await openingA

  const openingB = open()
  const reqsAfterB = socket().requests()
  const idB = reqsAfterB.find((r) => r.method === 'open' && r.id !== idA)!.id
  socket().deliverText({
    jsonrpc: '2.0',
    id: idB,
    result: { sessionId: OTHER_SID, ...OPEN_IDENTITY },
  })
  const sessionB = await openingB

  return { client, sessionA, sessionB, ws: socket() }
}

let consoleLog: MockInstance<typeof console.log>
let consoleWarn: MockInstance<typeof console.warn>

beforeEach(() => {
  MockWebSocket.last = null
  vi.stubGlobal('WebSocket', MockWebSocket)
  consoleLog = vi.spyOn(console, 'log').mockImplementation(() => undefined)
  consoleWarn = vi.spyOn(console, 'warn').mockImplementation(() => undefined)
})

afterEach(() => {
  vi.unstubAllGlobals()
  consoleLog.mockRestore()
  consoleWarn.mockRestore()
})

describe('ending sessions reports failure', () => {
  it('accepts a close result after the session has already exited', async () => {
    const { client, session, ws } = await connectedSession()
    const exited = vi.fn()
    const failed = vi.fn()
    session.onExit(exited)
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, ...OPEN_IDENTITY, cause: 'exited', status: 0 },
    })
    await vi.waitFor(() => expect(exited).toHaveBeenCalled())

    session.close(failed)
    const request = ws.requests().find((r) => r.method === 'close')!
    expect(request.params).toEqual({ sessionId: SID })
    ws.deliverText({ jsonrpc: '2.0', id: request.id, result: {} })
    await flushMicrotasks()
    expect(failed).not.toHaveBeenCalled()
    client.close()
  })

  it('reports a rejected close instead of silently claiming termination', async () => {
    const { client, session, ws } = await connectedSession()
    const failed = vi.fn()
    session.close(failed)
    const request = ws.requests().find((r) => r.method === 'close')!
    ws.deliverText({
      jsonrpc: '2.0',
      id: request.id,
      error: { code: -32603, message: 'Session termination failed' },
    })
    await vi.waitFor(() =>
      expect(failed).toHaveBeenCalledWith(
        expect.objectContaining({ message: 'Session termination failed' }),
      ),
    )
    client.close()
  })
})

describe('session.intent', () => {
  it('presents the epoch the open ack seated and returns its typed outcome', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('key', 'Enter')
    const request = ws.requests().find((candidate) => candidate.method === 'session.intent')

    expect(request).toBeDefined()
    expect(request?.params).toEqual({
      sessionId: SID,
      accessEpoch: 3,
      kind: 'key',
      payload: btoa('Enter'),
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: request!.id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 7, accessEpoch: 3 },
    })
    await expect(pending).resolves.toEqual({
      state: 'executed',
      bytesWritten: 1,
      fenceAfter: 7,
      accessEpoch: 3,
    })
  })

  // A revocation lands between two keystrokes: the epoch the handle holds goes
  // stale, the session refuses with access_revoked and writes NOTHING, and the
  // answer names the epoch in force. The intent is presented again on the same
  // socket with that epoch — once — so the keystroke is a round trip rather
  // than a keystroke lost (nocx-zg3k3.3.1).
  it('re-presents a refusal that wrote nothing, with the epoch the refusal named', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('key', 'Enter')

    const first = ws.requests().filter((candidate) => candidate.method === 'session.intent')[0]
    expect(first.params).toEqual({
      sessionId: SID,
      accessEpoch: 3,
      kind: 'key',
      payload: btoa('Enter'),
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: first.id,
      result: {
        state: 'refused',
        bytesWritten: 0,
        fenceAfter: 4,
        accessEpoch: 9,
        refusal: { cause: 'access_revoked' },
      },
    })

    await flushMicrotasks()
    const resent = ws.requests().filter((candidate) => candidate.method === 'session.intent')
    expect(resent).toHaveLength(2)
    expect(resent[1].params).toEqual({
      sessionId: SID,
      accessEpoch: 9,
      kind: 'key',
      payload: btoa('Enter'),
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: resent[1].id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 5, accessEpoch: 9 },
    })
    await expect(pending).resolves.toEqual({
      state: 'executed',
      bytesWritten: 1,
      fenceAfter: 5,
      accessEpoch: 9,
    })
    expect(session.accessEpoch).toBe(9)
  })

  // Once, and only once: an answer that names the epoch already presented is
  // not a re-seating, so the refusal stands rather than looping. A loop here
  // would be a livelock around a control-plane call on every keystroke.
  it('does not re-present a refusal that named the epoch it was given', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('key', 'Enter')
    const first = ws.requests().filter((candidate) => candidate.method === 'session.intent')[0]
    ws.deliverText({
      jsonrpc: '2.0',
      id: first.id,
      result: {
        state: 'refused',
        bytesWritten: 0,
        fenceAfter: 4,
        accessEpoch: 3,
        refusal: { cause: 'access_revoked' },
      },
    })
    await expect(pending).resolves.toMatchObject({ state: 'refused' })
    expect(ws.requests().filter((candidate) => candidate.method === 'session.intent')).toHaveLength(
      1,
    )
  })

  // EVERY OTHER REFUSAL THAT WROTE NOTHING IS ALSO THE PERSON'S TO MAKE
  // (nocx-atpw5.1.38). design §6.5's `refused` wrote nothing, so one more
  // presentation is the first write, not a second one — and the causes that
  // cannot change their answer are the only ones left alone.
  it('presents a keystroke again when a refusal wrote nothing and named a cause it can change', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('text', 'h')
    const first = ws.requests().filter((candidate) => candidate.method === 'session.intent')[0]
    ws.deliverText({
      jsonrpc: '2.0',
      id: first.id,
      result: {
        state: 'refused',
        bytesWritten: 0,
        fenceAfter: 4,
        accessEpoch: 3,
        refusal: { cause: 'busy' },
      },
    })
    // A backpressured cause is presented again after a short wait, so the
    // second request is polled for rather than assumed on the next microtask.
    await expect
      .poll(
        () => ws.requests().filter((candidate) => candidate.method === 'session.intent').length,
        { timeout: 2_000 },
      )
      .toBe(2)
    const resent = ws.requests().filter((candidate) => candidate.method === 'session.intent')
    // The epoch it already held: a busy session is not a re-seating, and the
    // intent is unchanged.
    expect(resent[1].params).toEqual({
      sessionId: SID,
      accessEpoch: 3,
      kind: 'text',
      payload: btoa('h'),
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: resent[1].id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 5, accessEpoch: 3 },
    })
    await expect(pending).resolves.toMatchObject({ state: 'executed', bytesWritten: 1 })
  })

  it.each([
    ['focus', 'in', 'busy'],
    ['focus', 'in', 'commit_deadline'],
    ['key', 'enter', 'commit_deadline'],
  ] as const)(
    'settles a refused %s (%s, %s) before presenting the next input',
    async (kind, payload, cause) => {
      const { session, ws } = await connectedSession()
      const attempts = () =>
        ws.requests().filter((candidate) => candidate.method === 'session.intent')
      vi.useFakeTimers()
      try {
        const pending = session.intent(kind, payload)
        ws.deliverText({
          jsonrpc: '2.0',
          id: attempts()[0].id,
          result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause } },
        })
        await vi.advanceTimersByTimeAsync(250)
        expect(attempts()).toHaveLength(1)
        await expect(pending).resolves.toMatchObject({ state: 'refused', refusal: { cause } })

        const next = session.intent('text', 'x')
        expect(attempts()[1].params).toMatchObject({ kind: 'text', payload: btoa('x') })
        ws.deliverText({
          jsonrpc: '2.0',
          id: attempts()[1].id,
          result: { state: 'executed', bytesWritten: 1, fenceAfter: 5, accessEpoch: 3 },
        })
        await expect(next).resolves.toMatchObject({ state: 'executed', bytesWritten: 1 })
      } finally {
        vi.useRealTimers()
      }
    },
  )

  it('an expired focus report releases the first key without touching the other SSH session', async () => {
    const { sessionA, sessionB, ws } = await twoSessions('ssh:test:1')
    const requests = () => ws.requests().filter((request) => request.method === 'session.intent')
    vi.useFakeTimers()
    try {
      const first = sessionA.intent('focus', 'in').then(() => sessionA.intent('key', 'enter'))
      const other = sessionB.intent('text', 'b')
      ws.deliverText({
        jsonrpc: '2.0',
        id: requests()[0].id,
        result: {
          state: 'refused',
          bytesWritten: 0,
          fenceAfter: 0,
          refusal: { cause: 'commit_deadline' },
        },
      })
      await vi.advanceTimersByTimeAsync(250)
      expect(requests().map((request) => request.params)).toEqual([
        expect.objectContaining({ sessionId: SID, kind: 'focus' }),
        expect.objectContaining({ sessionId: OTHER_SID, kind: 'text' }),
        expect.objectContaining({ sessionId: SID, kind: 'key' }),
      ])
      for (const request of requests().slice(1)) {
        ws.deliverText({
          jsonrpc: '2.0',
          id: request.id,
          result: { state: 'executed', bytesWritten: 1, fenceAfter: 1 },
        })
      }
      await expect(Promise.all([first, other])).resolves.toEqual([
        expect.objectContaining({ state: 'executed' }),
        expect.objectContaining({ state: 'executed' }),
      ])
    } finally {
      vi.useRealTimers()
    }
  })

  // A RE-PRESENTATION KEEPS THE FRAMING (nocx-evj4b.1.2). A composer submit
  // behind a live integration asks for a bare paste, and the queue that
  // re-presents a backpressured intent must deliver the SAME encoding: the
  // wait is about when the intent is presented, never about how. Asserting
  // the retried request is the whole test — a retry that dropped the
  // parameter would send `auto` here and bracket a line the surface
  // deliberately did not.
  it('keeps a bare paste bare when backpressure presents it again', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const pending = session.intent('paste', 'echo hi', 'bare')
    expect(attempts()[0].params).toEqual({
      sessionId: SID,
      accessEpoch: 3,
      kind: 'paste',
      payload: btoa('echo hi'),
      framing: 'bare',
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'busy' } },
    })
    await expect.poll(() => attempts().length, { timeout: 2_000 }).toBe(2)
    expect(attempts()[1].params, 'the retry presents the same paste, not a re-framed one').toEqual({
      sessionId: SID,
      accessEpoch: 3,
      kind: 'paste',
      payload: btoa('echo hi'),
      framing: 'bare',
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[1].id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 6, accessEpoch: 3 },
    })
    await expect(pending).resolves.toMatchObject({ state: 'executed', bytesWritten: 1 })
  })

  // THE SAME RULE ON THE RE-SEATING PATH. A revoked epoch re-presents the
  // intent once with the epoch the refusal named; the framing is the intent's,
  // so it rides that presentation too (nocx-evj4b.1.2).
  it('keeps a bare paste bare when a revocation re-presents it', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const pending = session.intent('paste', 'echo hi', 'bare')
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: {
        state: 'refused',
        bytesWritten: 0,
        fenceAfter: 4,
        accessEpoch: 9,
        refusal: { cause: 'access_revoked' },
      },
    })
    await expect.poll(() => attempts().length, { timeout: 2_000 }).toBe(2)
    expect(attempts()[1].params).toEqual({
      sessionId: SID,
      accessEpoch: 9,
      kind: 'paste',
      payload: btoa('echo hi'),
      framing: 'bare',
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[1].id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 6, accessEpoch: 9 },
    })
    await expect(pending).resolves.toMatchObject({ state: 'executed', bytesWritten: 1 })
  })

  // A BUSY SESSION IS BACKPRESSURE, NOT AN ANSWER ABOUT THE CHARACTER
  // (nocx-evj4b.1.12): the queue fills and drains, and the keystroke is still
  // the person's to make. It is presented again after the queue has had a
  // moment — bounded, so a burst cannot spin the control plane.
  it('presents a keystroke again after a busy refusal, until the queue has drained', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('text', 'h')
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'busy' } },
    })
    await expect.poll(() => attempts().length, { timeout: 2_000 }).toBe(2)
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[1].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 5, refusal: { cause: 'busy' } },
    })
    await expect.poll(() => attempts().length, { timeout: 2_000 }).toBe(3)
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[2].id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 6, accessEpoch: 3 },
    })
    await expect(pending).resolves.toMatchObject({ state: 'executed', bytesWritten: 1 })
  })

  // AND IT DOES NOT END WHILE THE SESSION LIVES (nocx-evj4b.1.12). No attempt
  // bound: the queue awaits this call, so the keystroke stays at the head and
  // every later key waits behind it. The wait doubles and then caps, so a
  // permanently backpressured session costs a handful of round trips a second.
  it('keeps presenting a busy keystroke while the session lives, and never drops it', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('text', 'h')
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    for (let n = 0; n < 8; n += 1) {
      ws.deliverText({
        jsonrpc: '2.0',
        id: attempts()[n].id,
        result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'busy' } },
      })
      await expect.poll(() => attempts().length, { timeout: 3_000 }).toBe(n + 2)
    }
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[8].id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 5, accessEpoch: 3 },
    })
    await expect(pending).resolves.toMatchObject({ state: 'executed', bytesWritten: 1 })
    expect(attempts()).toHaveLength(9)
  })

  // AND IT ENDS WITH THE SESSION. The queued input belongs to the session that
  // is gone; the next presentation rejects, and the queue's caller drops that
  // input with the session — which is not a silent loss of a keystroke while
  // somebody could still take it.
  it('stops presenting when the session ends, so its input dies with it', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const pending = session.intent('text', 'h')
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'busy' } },
    })
    await expect.poll(() => attempts().length, { timeout: 2_000 }).toBe(2)
    ws.serverHangsUp()
    await expect(pending).rejects.toBeTruthy()
    const seen = attempts().length
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(attempts().length).toBe(seen)
  })

  // ONLY BACKPRESSURE IS WAITED FOR (nocx-evj4b.1.12). The generic `refused` —
  // the helper's catch-all for an error it has no sentinel for, which is what
  // a mouse motion the program's modes do not report used to become — is not
  // evidence that a second presentation would land. It ends at once, and the
  // log names it, so the next failure block says which event reached a
  // person's key.
  it('does not present a refusal whose cause is not backpressure, and never loops on it', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const pending = session.intent('mouse', 'motion none 4 5')
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: {
        state: 'refused',
        bytesWritten: 0,
        fenceAfter: 4,
        refusal: { cause: 'refused' },
      },
    })
    await expect(pending).resolves.toMatchObject({ state: 'refused' })
    await new Promise((resolve) => setTimeout(resolve, 60))
    expect(attempts()).toHaveLength(1)
  })

  // AND NEITHER IS A CAUSE THIS LAYER DOES NOT KNOW. A refusal that names
  // nothing is not a promise that the answer would change on a second ask.
  it('does not present a refusal with no cause named at all', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const pending = session.intent('key', 'a')
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 4 },
    })
    await expect(pending).resolves.toMatchObject({ state: 'refused' })
    await new Promise((resolve) => setTimeout(resolve, 60))
    expect(attempts()).toHaveLength(1)
  })

  // AND THE PERSON'S INTERRUPT ENDS A WAIT IN PROGRESS (nocx-evj4b.1.12). The
  // retry has no attempt bound, so it must be releasable: the queue is serial,
  // and an intent waiting behind it is the defect the cancellation prevents.
  it('ends a waiting retry when the person interrupts, and does not re-present it', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const pending = session.intent('text', 'h')
    // Drive the wait to its 250 ms cap, so the release is a fact the test can
    // see rather than a coincidence of scheduling.
    for (let n = 0; n < 8; n += 1) {
      ws.deliverText({
        jsonrpc: '2.0',
        id: attempts()[n].id,
        result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'busy' } },
      })
      await expect.poll(() => attempts().length, { timeout: 3_000 }).toBe(n + 2)
    }
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[8].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 5, refusal: { cause: 'busy' } },
    })
    await new Promise((resolve) => setTimeout(resolve, 25))
    session.cancelPendingIntents()
    await expect(pending).resolves.toMatchObject({ state: 'refused' })
    await new Promise((resolve) => setTimeout(resolve, 400))
    expect(attempts()).toHaveLength(9)
  })

  // RACE ONE (nocx-evj4b.1.12): the interrupt lands while the presentation is
  // IN FLIGHT — no wait is being held yet — and the busy answer arrives after
  // it. The answer must end the intent, not start a retry the interrupt is
  // behind.
  it('ends an intent the interrupt cancelled while its presentation was in flight', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const pending = session.intent('text', 'h')
    session.cancelPendingIntents()
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'busy' } },
    })
    await expect(pending).resolves.toMatchObject({ state: 'refused' })
    await new Promise((resolve) => setTimeout(resolve, 60))
    expect(attempts()).toHaveLength(1)
  })

  // RACE TWO (nocx-evj4b.1.12): a second intent was already presented when the
  // interrupt arrived (the pane's queue can have one call in flight while
  // another was presented at the handle), and its own busy answer must end it
  // for the same reason — the interrupt is not to be held behind a retry of
  // either, and releasing A is not what cancels B.
  it('ends a second presented intent the interrupt cancelled, when its own busy answer arrives', async () => {
    const { session, ws } = await connectedSession()
    const attempts = (): ReturnType<typeof ws.requests> =>
      ws.requests().filter((candidate) => candidate.method === 'session.intent')
    const first = session.intent('text', 'a')
    const second = session.intent('text', 'b')
    await expect.poll(() => attempts().length, { timeout: 2_000 }).toBe(2)
    session.cancelPendingIntents()
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[0].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'busy' } },
    })
    await expect(first).resolves.toMatchObject({ state: 'refused' })
    ws.deliverText({
      jsonrpc: '2.0',
      id: attempts()[1].id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 5, refusal: { cause: 'busy' } },
    })
    await expect(second).resolves.toMatchObject({ state: 'refused' })
    await new Promise((resolve) => setTimeout(resolve, 60))
    expect(attempts()).toHaveLength(2)
  })

  // AND NOT THE ONES THAT CANNOT CHANGE THEIR ANSWER. `closing` means this
  // incarnation is going away; a second attempt costs a round trip and is
  // refused for the same reason.
  it('does not present a keystroke again when the refusal cannot change', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('text', 'h')
    const first = ws.requests().filter((candidate) => candidate.method === 'session.intent')[0]
    ws.deliverText({
      jsonrpc: '2.0',
      id: first.id,
      result: { state: 'refused', bytesWritten: 0, fenceAfter: 4, refusal: { cause: 'closing' } },
    })
    await expect(pending).resolves.toMatchObject({ state: 'refused' })
    expect(ws.requests().filter((candidate) => candidate.method === 'session.intent')).toHaveLength(
      1,
    )
  })

  // A PARTIAL WRITE IS NEVER RE-PRESENTED. bytesWritten > 0 means the program
  // received bytes, and sending them again would type the person's input twice.
  it('never re-presents an intent that wrote something', async () => {
    const { session, ws } = await connectedSession()
    const pending = session.intent('text', 'hi')
    const first = ws.requests().filter((candidate) => candidate.method === 'session.intent')[0]
    ws.deliverText({
      jsonrpc: '2.0',
      id: first.id,
      result: {
        state: 'failed_partial',
        bytesWritten: 1,
        fenceAfter: 4,
        accessEpoch: 9,
        refusal: { cause: 'access_revoked' },
      },
    })
    await expect(pending).resolves.toMatchObject({ state: 'failed_partial', bytesWritten: 1 })
    expect(ws.requests().filter((candidate) => candidate.method === 'session.intent')).toHaveLength(
      1,
    )
  })

  // A handle that holds no epoch presents none: the params carry no
  // accessEpoch at all, rather than a number nobody observed. The refusal
  // names the one in force, and the re-presentation above carries it.
  it('presents no epoch when the open ack carried none', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const openID = socket().requests()[0].id
    socket().deliverText({
      jsonrpc: '2.0',
      id: openID,
      result: { sessionId: SID, ...OPEN_IDENTITY },
    })
    const session = await opening

    const pending = session.intent('text', 'hi')
    const request = socket()
      .requests()
      .filter((candidate) => candidate.method === 'session.intent')[0]
    expect(request.params).toEqual({ sessionId: SID, kind: 'text', payload: btoa('hi') })
    socket().deliverText({
      jsonrpc: '2.0',
      id: request.id,
      result: {
        state: 'refused',
        bytesWritten: 0,
        fenceAfter: 0,
        accessEpoch: 1,
        refusal: { cause: 'access_revoked' },
      },
    })
    await flushMicrotasks()
    const resent = socket()
      .requests()
      .filter((candidate) => candidate.method === 'session.intent')
    expect(resent).toHaveLength(2)
    expect(resent[1].params).toEqual({
      sessionId: SID,
      accessEpoch: 1,
      kind: 'text',
      payload: btoa('hi'),
    })
    socket().deliverText({
      jsonrpc: '2.0',
      id: resent[1].id,
      result: { state: 'executed', bytesWritten: 1, fenceAfter: 1, accessEpoch: 1 },
    })
    await expect(pending).resolves.toMatchObject({ state: 'executed' })
  })

  // The kinds are the whole of the runtime's intent vocabulary, and a renderer
  // sends all five: a click and a focus change are input a person produced and
  // nobody else can report them (nocx-zg3k3.3.1). A client that could only
  // spell the printable three would make a click unrepresentable here, and the
  // helper would never be asked what the program's mouse mode says.
  it('carries every kind of input, not only the printable ones', async () => {
    const { session, ws } = await connectedSession()
    const kinds: SessionIntentKind[] = ['key', 'text', 'paste', 'mouse', 'focus']
    // The payloads as the CALLER spells them — what the person did. The wire's
    // base64 is the handle's business, asserted below.
    const payloads = ['Ctrl+Left', 'hi', 'hi\nthere', 'press left 2 3', 'in']
    const onTheWire = payloads.map((payload) => btoa(payload))

    for (let i = 0; i < kinds.length; i++) {
      const pending = session.intent(kinds[i], payloads[i])
      const sent = ws.requests().filter((candidate) => candidate.method === 'session.intent')
      const request = sent[sent.length - 1]
      expect(request?.params).toEqual({
        sessionId: SID,
        accessEpoch: 3,
        kind: kinds[i],
        payload: onTheWire[i],
      })
      ws.deliverText({
        jsonrpc: '2.0',
        id: request.id,
        result: { state: 'executed', bytesWritten: 1, fenceAfter: i, accessEpoch: 3 },
      })
      await expect(pending).resolves.toEqual({
        state: 'executed',
        bytesWritten: 1,
        fenceAfter: i,
        accessEpoch: 3,
      })
    }
  })
})

describe('connect', () => {
  it('resolves once the handshake completes', async () => {
    const client = new WSClient(mockDispatcher())
    let resolved = false
    client.dispatcher.onConnect(() => {
      resolved = true
    })
    client.start()
    await Promise.resolve()

    expect(resolved).toBe(false)
    socket().serverAccepts()

    expect(resolved).toBe(true)
    expect(client.connected).toBe(true)
  })

  it('dials the local session endpoint on the given port', async () => {
    const client = new WSClient(mockDispatcher(1234))
    client.start()
    await Promise.resolve()
    expect(socket().url).toBe('ws://127.0.0.1:1234/session')
    socket().serverAccepts()
  })

  it('can dial a non-default host (plain-browser dev path)', async () => {
    const client = new WSClient(mockDispatcher(1234, 'vm-agents'))
    client.start()
    await Promise.resolve()
    expect(socket().url).toBe('ws://vm-agents:1234/session')
    socket().serverAccepts()
  })

  it('asks for arraybuffer frames, not blobs', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    expect(socket().binaryType).toBe('arraybuffer')
    socket().serverAccepts()
  })

  it('moves to waiting when the socket errors', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverFails()
    await Promise.resolve()
    expect(client.connected).toBe(false)
    expect(client.dispatcher.connectionState.kind).toBe('waiting')
  })

  it('leaves the connection usable but with no sessions yet', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    expect(client.connected).toBe(true)
  })
})

describe('openSession', () => {
  it('sends a JSON-RPC open carrying the initial grid size', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    void client.openSession({ cols: 132, rows: 43, xpixel: 0, ypixel: 0 })
    const [req] = socket().requests()

    expect(req.method).toBe('open')
    expect(typeof req.id).toBe('number')
    expect(req.params).toEqual({ cols: 132, rows: 43, xpixel: 0, ypixel: 0 })
  })

  // nocx-tr2n, superseding nocx-4ff.10: the renderer no longer says whether
  // a session may be integrated. It asked with `enhanced`, and the two ssh
  // openers below never did — so an ssh tab never got a lifecycle channel
  // and could never show a block. The backend asks for every session now,
  // and the renderer must not reintroduce a way to answer.
  it('never asks for integration — every opener sends the same params (nocx-tr2n)', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const connection = new ConnectionClient(client)
    void client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    void connection.openProfile({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 }, 'ssh:test:1')
    void connection.openByHost({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 }, 'pi@192.0.2.93')

    for (const req of socket().requests()) {
      expect(req.params).not.toHaveProperty('enhanced')
    }
  })

  // ── the open names the pane it is opening (nocx-rtg0.29) ──────────────
  //
  // The renderer is the only end that knows WHICH pane it is opening. The
  // backend walks pane → tab → workspace itself and, told nothing, can only
  // answer "the default" — so an opener that drops the id leaves every
  // block this session records anchored on nothing.
  describe('the open names the pane it is opening (nocx-rtg0.29)', () => {
    const PANE = '0199c5e2-8f3a-7c41-b9d6-2e7a04f18b53'

    async function connected(): Promise<WSClient> {
      const client = new WSClient(mockDispatcher())
      client.start()
      await Promise.resolve()
      socket().serverAccepts()

      return client
    }

    it('carries it on a local open', async () => {
      const client = await connected()
      void client.openSession({ cols: 132, rows: 43, xpixel: 0, ypixel: 0 }, { paneId: PANE })
      expect(socket().requests()[0].params).toEqual({
        cols: 132,
        rows: 43,
        xpixel: 0,
        ypixel: 0,
        paneId: PANE,
      })
    })

    it('carries it on a profile ssh open', async () => {
      const client = await connected()
      void new ConnectionClient(client).openProfile(
        { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
        'ssh:test:1',
        { paneId: PANE },
      )
      expect(socket().requests()[0].params).toEqual({
        cols: 80,
        rows: 24,
        xpixel: 0,
        ypixel: 0,
        kind: 'ssh',
        profileId: 'ssh:test:1',
        paneId: PANE,
      })
    })

    it('carries it on a direct-host ssh open — an ssh tab is a pane too', async () => {
      const client = await connected()
      void new ConnectionClient(client).openByHost(
        { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
        '192.0.2.93',
        'pi',
        undefined,
        { paneId: PANE },
      )
      expect(socket().requests()[0].params).toEqual({
        cols: 80,
        rows: 24,
        xpixel: 0,
        ypixel: 0,
        kind: 'ssh',
        host: '192.0.2.93',
        user: 'pi',
        paneId: PANE,
      })
    })

    // "Absent is legitimate — a session attached to no recorded pane" is
    // what validateOpenRaw says, while a MALFORMED id is refused (-32602).
    // An empty string is the second of those, not the first, so the key
    // comes OFF the params rather than riding along blank.
    it('omits the key entirely when there is no pane row, on all three openers', async () => {
      const client = await connected()
      const connection = new ConnectionClient(client)
      void client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
      void connection.openProfile({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 }, 'ssh:test:1')
      void connection.openByHost({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 }, '192.0.2.93', 'pi')

      const requests = socket().requests()
      expect(requests).toHaveLength(3)
      for (const req of requests) {
        expect(req.params).not.toHaveProperty('paneId')
      }
    })
  })

  // ── the open carries the port the person chose (nocx-u0yy1) ─────────────
  //
  // Quick Connect's `host:port` names a destination, and the destination's
  // port is where the pane DIALS. It used to stop at the pane: the open
  // carried host and user and no port, so the pane's shell went to 22 while
  // the authentication the person watched succeed went to the port they typed
  // (ALX-999/ALX-1005).
  describe('the open carries the port the person chose (nocx-u0yy1)', () => {
    async function connected(): Promise<WSClient> {
      const client = new WSClient(mockDispatcher())
      client.start()
      await Promise.resolve()
      socket().serverAccepts()

      return client
    }

    it('sends the port on a direct-host ssh open', async () => {
      const client = await connected()
      void new ConnectionClient(client).openByHost(
        { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
        'srv-01',
        'pi',
        2222,
      )
      expect(socket().requests()[0].params).toEqual({
        cols: 80,
        rows: 24,
        xpixel: 0,
        ypixel: 0,
        kind: 'ssh',
        host: 'srv-01',
        user: 'pi',
        port: 2222,
      })
    })

    // "Nobody named one" and "port 0" are DIFFERENT claims, and only the first
    // is legitimate: a zero would outrank an ~/.ssh/config Port directive and
    // silently mean something the person never said.
    it('leaves the key off entirely when nobody named a port', async () => {
      const client = await connected()
      void new ConnectionClient(client).openByHost(
        { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
        'srv-01',
        'pi',
      )
      expect(socket().requests()[0].params).not.toHaveProperty('port')
    })

    // A SAVED CONNECTION's port belongs to the connection, not to one open of
    // it, so a profile open carries no port at all.
    it('never sends a port on a profile open', async () => {
      const client = await connected()
      void new ConnectionClient(client).openProfile(
        { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
        'ssh:test:1',
      )
      expect(socket().requests()[0].params).not.toHaveProperty('port')
    })
  })

  // The workspace is DERIVED, never sent: the renderer has no name for the
  // default because the default never renders, so the ack is the only place
  // it learns where the session landed (nocx-fraus).
  it('reads the workspace the backend resolved for the session (nocx-fraus)', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const openID = socket().requests()[0].id
    socket().deliverText({
      jsonrpc: '2.0',
      id: openID,
      result: { sessionId: SID, ...OPEN_IDENTITY, workspaceId: 'workspace:default' },
    })

    await expect(opening.then((s) => s.workspaceId)).resolves.toBe('workspace:default')
  })

  it('resolves with a SessionHandle carrying the server-assigned id (AD-7)', async () => {
    const { session } = await connectedSession()
    expect(session.sessionId).toBe(SID)
  })

  it('rejects on a JSON-RPC error response', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const id = socket().requests()[0].id
    socket().deliverText({
      jsonrpc: '2.0',
      id,
      error: { code: -32603, message: 'pty spawn failed' },
    })

    await expect(opening).rejects.toThrow('pty spawn failed')
  })

  it('rejects a session-id the server should never have sent', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const id = socket().requests()[0].id
    socket().deliverText({ jsonrpc: '2.0', id, result: { sessionId: 'not-a-session-id' } })

    await expect(opening).rejects.toThrow(/invalid session-id/)
  })

  it('rejects — rather than hanging forever — when the socket dies mid-open', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    socket().serverHangsUp()

    await expect(opening).rejects.toThrow('ws closed')
  })

  it('ignores a response correlated to some other request id', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    let settled = false
    const opening = client
      .openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
      .finally(() => (settled = true))
    const id = socket().requests()[0].id ?? 0
    socket().deliverText({
      jsonrpc: '2.0',
      id: id + 999,
      result: { sessionId: SID, ...OPEN_IDENTITY },
    })
    await Promise.resolve()

    expect(settled).toBe(false)

    socket().deliverText({ jsonrpc: '2.0', id, result: { sessionId: SID, ...OPEN_IDENTITY } })
    await opening
  })

  it('survives a control frame that is not JSON', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    expect(() => socket().deliverText('}{ not json')).not.toThrow()

    const id = socket().requests()[0].id
    socket().deliverText({ jsonrpc: '2.0', id, result: { sessionId: SID, ...OPEN_IDENTITY } })
    await opening
  })
})

describe('session.integrationChanged', () => {
  it('delivers the current status when it arrived before the pane subscribed', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    const ws = socket()
    ws.serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const openID = ws.requests()[0].id
    ws.deliverText({
      jsonrpc: '2.0',
      id: openID,
      result: { sessionId: SID, ...OPEN_IDENTITY, awaitsIntegration: true },
    })
    const session = await opening
    const fact: SessionIntegrationChanged = {
      sessionId: SID,
      ...OPEN_IDENTITY,
      status: 'integrated',
      shell: '/bin/bash',
    }
    ws.deliverText({ jsonrpc: '2.0', method: 'session.integrationChanged', params: fact })

    const seen: SessionIntegrationChanged[] = []
    const unsubscribe = session.onIntegrationChanged((received) => seen.push(received))

    expect(seen).toEqual([fact])
    unsubscribe()

    const remounted: SessionIntegrationChanged[] = []
    session.onIntegrationChanged((received) => remounted.push(received))
    expect(remounted).toEqual([fact])
  })
})

describe('send', () => {
  it('frames input for the open session', async () => {
    const { session, ws } = await connectedSession()
    session.send('ls\n')

    const [frame] = ws.binaryFrames()
    expect(frame[0]).toBe(FRAME_VERSION)
    expect(frame[1]).toBe(MSG_TYPE_DATA)
    expect(
      Array.from(frame.slice(2, FRAME_HEADER_SIZE))
        .map((b) => b.toString(16).padStart(2, '0'))
        .join(''),
    ).toBe(SID)
    expect(new TextDecoder().decode(frame.slice(FRAME_HEADER_SIZE))).toBe('ls\n')
  })

  it('drops input after the session is closed', async () => {
    const { session, ws } = await connectedSession()
    session.close()
    session.send('ls\n')
    expect(ws.binaryFrames()).toHaveLength(0)
  })
})

describe('inbound data', () => {
  it('acks raw bytes without a text consumer and ignores unknown or malformed frames', async () => {
    vi.useFakeTimers()
    try {
      const { ws, client } = await connectedSession()
      ws.deliverBinary(encodeFrame(OTHER_SID, new Uint8Array(12)))
      ws.deliverBinary(new Uint8Array([FRAME_VERSION, MSG_TYPE_DATA, 0x00]).buffer)
      // Invalid UTF-8 and split sequences are still byte offsets, not text.
      ws.deliverBinary(encodeFrame(SID, new Uint8Array([0xff, 0xe2])))
      ws.deliverBinary(encodeFrame(SID, new Uint8Array([0x82, 0xac])))
      vi.advanceTimersByTime(ACK_INTERVAL_MS)
      expect(
        ws
          .requests()
          .filter((r) => r.method === 'ack')
          .map((r) => r.params),
      ).toEqual([{ sessionId: SID, offset: 4 }])
      expect(client.connected).toBe(true)
      client.close()
    } finally {
      vi.useRealTimers()
    }
  })

  it('jumps the live byte cursor across an ordered gap', async () => {
    const { session, ws, client } = await connectedSession()
    const gaps: { start: number; end: number; reason: string }[] = []
    session.onOutputGap((gap) => gaps.push(gap))

    const euro = new TextEncoder().encode('€')
    ws.deliverBinary(encodeFrame(SID, euro.slice(0, 1)))
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.outputGap',
      params: { sessionId: SID, start: 1, end: 7, reason: 'host-window' },
    })
    expect(gaps).toEqual([{ sessionId: SID, start: 1, end: 7, reason: 'host-window' }])
    const acks = ws.requests().filter((request) => request.method === 'ack')
    expect(acks[acks.length - 1]?.params).toEqual({
      sessionId: SID,
      offset: 7,
    })
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('later')))

    expect(
      (client as unknown as { sessions: Map<string, { offset: number }> }).sessions.get(SID)
        ?.offset,
    ).toBe(12)
  })

  it('surfaces an already-crossed gap informationally without changing stream state', async () => {
    const { session, ws, client } = await connectedSession()
    const gaps: { start: number; end: number; reason: string }[] = []
    session.onOutputGap((gap) => gaps.push(gap))

    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('abc')))
    ws.deliverBinary(encodeFrame(SID, new Uint8Array([0xe2])))
    const state = (client as unknown as { sessions: Map<string, { offset: number }> }).sessions.get(
      SID,
    )!
    expect(state.offset).toBe(4)
    const acksBeforeInfo = ws
      .requests()
      .filter((request) => request.method === 'ack')
      .map((request) => request.params)

    const firstInfo = {
      jsonrpc: '2.0',
      method: 'session.outputGap',
      params: { sessionId: SID, start: 1, end: 2, reason: 'hostWindow' },
    }
    ws.deliverText(firstInfo)
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.outputGap',
      params: { sessionId: SID, start: 0, end: 1, reason: 'hostWindow' },
    })
    ws.deliverText(firstInfo)

    expect(gaps).toEqual([
      { sessionId: SID, start: 1, end: 2, reason: 'hostWindow' },
      { sessionId: SID, start: 0, end: 1, reason: 'hostWindow' },
    ])
    expect(state.offset).toBe(4)
    expect(
      ws
        .requests()
        .filter((request) => request.method === 'ack')
        .map((request) => request.params),
    ).toEqual(acksBeforeInfo)

    ws.deliverBinary(encodeFrame(SID, new Uint8Array([0x82, 0xac])))
    expect(state.offset).toBe(6)
  })

  it('surfaces an inconsistent gap as a protocol error and stops later bytes', async () => {
    const { session, ws, client } = await connectedSession()
    const errors: string[] = []
    session.onProtocolError((message) => errors.push(message))

    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('abc')))
    const state = (client as unknown as { sessions: Map<string, { offset: number }> }).sessions.get(
      SID,
    )!
    const acksBeforeError = ws
      .requests()
      .filter((request) => request.method === 'ack')
      .map((request) => request.params)
    expect(state.offset).toBe(3)

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.outputGap',
      params: { sessionId: SID, start: 4, end: 5, reason: 'hostWindow' },
    })

    expect(errors).toHaveLength(1)
    expect(errors[0]).toContain('protocol error')
    expect(state.offset).toBe(3)
    expect(
      ws
        .requests()
        .filter((request) => request.method === 'ack')
        .map((request) => request.params),
    ).toEqual(acksBeforeError)
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('later')))
    expect(state.offset).toBe(3)
  })

  it.each([
    { name: 'empty range', start: 3, end: 3 },
    { name: 'unsafe end', start: 3, end: Number.MAX_SAFE_INTEGER + 1 },
    { name: 'fractional start', start: 3.5, end: 4 },
    { name: 'missing end', start: 3 },
  ])('reports malformed known-session gap bounds ($name) and stops later bytes', async (bounds) => {
    const { session, ws, client } = await connectedSession()
    const errors: string[] = []
    session.onProtocolError((message) => errors.push(message))

    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('abc')))
    const state = (client as unknown as { sessions: Map<string, { offset: number }> }).sessions.get(
      SID,
    )!
    const acksBeforeError = ws
      .requests()
      .filter((request) => request.method === 'ack')
      .map((request) => request.params)
    expect(state.offset).toBe(3)

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.outputGap',
      params: { sessionId: SID, ...bounds, reason: 'hostWindow' },
    })

    expect(errors).toHaveLength(1)
    expect(errors[0]).toContain('malformed')
    expect(state.offset).toBe(3)
    expect(
      ws
        .requests()
        .filter((request) => request.method === 'ack')
        .map((request) => request.params),
    ).toEqual(acksBeforeError)
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('later')))
    expect(state.offset).toBe(3)
  })

  it('shows a visible protocol error instead of growing an unbounded gap dedupe set', async () => {
    const { session, ws, client } = await connectedSession()
    const gaps: { start: number; end: number }[] = []
    const errors: string[] = []
    session.onOutputGap((gap) => gaps.push(gap))
    session.onProtocolError((message) => errors.push(message))

    ws.deliverBinary(encodeFrame(SID, new Uint8Array(129)))
    const state = (client as unknown as { sessions: Map<string, { offset: number }> }).sessions.get(
      SID,
    )!
    expect(state.offset).toBe(129)
    for (let start = 0; start < 128; start++) {
      ws.deliverText({
        jsonrpc: '2.0',
        method: 'session.outputGap',
        params: { sessionId: SID, start, end: start + 1, reason: 'hostWindow' },
      })
    }
    expect(gaps).toHaveLength(128)

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.outputGap',
      params: { sessionId: SID, start: 128, end: 129, reason: 'hostWindow' },
    })
    expect(errors).toHaveLength(1)
    expect(errors[0]).toContain('deduplication limit')
    expect(gaps).toHaveLength(128)
    expect(state.offset).toBe(129)
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('later')))
    expect(state.offset).toBe(129)
  })
})

// The screen plane (msg-type 0x02) is NOT the byte path: a frame is one whole
// session.frame document, and counting it into the replay offset or acking it
// would corrupt AD-9 accounting with bytes nobody wrote.
describe('screen frames (msg-type 0x02)', () => {
  let consoleDebug: MockInstance<typeof console.debug>

  beforeEach(() => {
    consoleDebug = vi.spyOn(console, 'debug').mockImplementation(() => undefined)
  })

  afterEach(() => {
    consoleDebug.mockRestore()
  })

  function offsetOf(client: WSClient, sid: string): number {
    // `sessions` is private. The offset-tracking describes below read the
    // same map the same way; this is the one helper for this describe.
    const sessions = Reflect.get(client, 'sessions') as Map<string, { offset: number }>
    return sessions.get(sid)?.offset ?? -1
  }

  it('routes a screen frame to its own session, parsed once', async () => {
    const { sessionA, sessionB, ws } = await twoSessions()
    const seenA: unknown[] = []
    const seenB: unknown[] = []
    sessionA.onScreenFrame((f) => seenA.push(f))
    sessionB.onScreenFrame((f) => seenB.push(f))

    ws.deliverBinary(
      encodeFrame(SID, new TextEncoder().encode('{"revision":7}'), MSG_TYPE_METADATA),
    )

    expect(seenA).toEqual([{ revision: 7 }])
    expect(seenB).toEqual([])
  })

  // The paired assertion: the interleaving proves the planes are accounted
  // separately — the offset ends at exactly the 0x01 byte count, and the ack
  // that eventually fires names that same count.
  it('interleaved with byte frames, leaves offset and acks at the 0x01 byte count', async () => {
    vi.useFakeTimers()
    try {
      const { client, session, ws } = await connectedSession()
      const frames: unknown[] = []
      session.onScreenFrame((f) => frames.push(f))

      ws.deliverBinary(
        encodeFrame(SID, new TextEncoder().encode('{"revision":1}'), MSG_TYPE_METADATA),
      )
      ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('abc')))
      ws.deliverBinary(
        encodeFrame(SID, new TextEncoder().encode('{"revision":2}'), MSG_TYPE_METADATA),
      )

      expect(frames).toEqual([{ revision: 1 }, { revision: 2 }])
      expect(offsetOf(client, session.sessionId)).toBe(3)

      vi.advanceTimersByTime(ACK_INTERVAL_MS)
      const acks = ws.requests().filter((r) => r.method === 'ack')
      expect(acks).toHaveLength(1)
      expect(acks[0].params).toMatchObject({ sessionId: session.sessionId, offset: 3 })
    } finally {
      vi.useRealTimers()
    }
  })

  it('a screen frame alone never schedules an ack', async () => {
    vi.useFakeTimers()
    try {
      const { client, session, ws } = await connectedSession()
      session.onScreenFrame(() => undefined)

      ws.deliverBinary(
        encodeFrame(SID, new TextEncoder().encode('{"revision":1}'), MSG_TYPE_METADATA),
      )
      vi.advanceTimersByTime(ACK_INTERVAL_MS * 3)

      expect(ws.requests().filter((r) => r.method === 'ack')).toHaveLength(0)
      expect(offsetOf(client, session.sessionId)).toBe(0)
    } finally {
      vi.useRealTimers()
    }
  })

  it('drops a screen frame for a session the client does not hold, with one debug line', async () => {
    const { ws } = await connectedSession()

    expect(() =>
      ws.deliverBinary(
        encodeFrame(OTHER_SID, new TextEncoder().encode('{"revision":1}'), MSG_TYPE_METADATA),
      ),
    ).not.toThrow()

    const drops = consoleDebug.mock.calls.filter((c) => String(c[0]).includes('unknown session'))
    expect(drops).toHaveLength(1)
  })

  it('drops a screen frame whose payload is not a frame document, without throwing', async () => {
    const { session, ws } = await connectedSession()
    const frames: unknown[] = []
    session.onScreenFrame((f) => frames.push(f))

    expect(() =>
      ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('not json'), MSG_TYPE_METADATA)),
    ).not.toThrow()
    expect(frames).toEqual([])
  })
})

describe('a shell taken back after its channel was lost (design §5.4, C16)', () => {
  // THE FIELD REPORT THIS ROW EXISTS FOR: an interrupted session keeps its
  // record and blocks every frame and keystroke on purpose, and a
  // re-attachment is the answer that lifts both. Without this the pane is a
  // read-only grey rectangle over a shell that is alive and accepting input.
  const TAKEN_BACK = { instanceId: OPEN_IDENTITY.instanceId, sessionEpoch: 2 }
  const takenBackOpen = {
    sessionId: SID,
    ...TAKEN_BACK,
    workspaceId: 'ws-1',
    cwd: '/home/dev',
    integrationMode: 'auto',
    effectiveSize: { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
    parent: null,
    awaitsIntegration: false,
    accessEpoch: 3,
  }

  function blocked(client: WSClient): { protocolBlocked: boolean; offset: number } {
    const state = (
      client as unknown as { sessions: Map<string, { protocolBlocked: boolean; offset: number }> }
    ).sessions.get(SID)!
    return { protocolBlocked: state.protocolBlocked, offset: state.offset }
  }

  it('lifts the interrupt and resumes the stream at the offset the backend names', async () => {
    const { client, session, ws } = await connectedSession()
    const frames: unknown[] = []
    session.onScreenFrame((f) => frames.push(f))
    const attachments: string[] = []
    session.onAttachment((a) => attachments.push(a.kind))

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, ...OPEN_IDENTITY, cause: 'interrupted' },
    })
    expect(blocked(client).protocolBlocked).toBe(true)
    expect(attachments[attachments.length - 1]).toBe('unavailable')
    // Blocked is not "quiet": neither the screen nor the keyboard reaches the
    // session while the shell's survival is unknown.
    ws.deliverBinary(
      encodeFrame(SID, new TextEncoder().encode('{"revision":2}'), MSG_TYPE_METADATA),
    )
    const sentBefore = ws.binaryFrames().length
    client.sendToSession(SID, 'x')
    expect(ws.binaryFrames().length).toBe(sentBefore)
    expect(frames).toEqual([])

    // THE SHELL COMES BACK: same session id, new epoch, a nonzero resume
    // point (this machine's recording of that session ends there).
    client.adoptOpen(
      takenBackOpen as never,
      { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
      {
        takenBack: true,
        replayFrom: 4096,
      },
    )
    expect(blocked(client)).toEqual({ protocolBlocked: false, offset: 4096 })
    expect(attachments[attachments.length - 1]).toBe('attached')

    ws.deliverBinary(
      encodeFrame(SID, new TextEncoder().encode('{"revision":3}'), MSG_TYPE_METADATA),
    )
    expect(frames).toHaveLength(1)
    client.sendToSession(SID, 'x')
    expect(ws.binaryFrames().length).toBe(sentBefore + 1)
    // The bytes are counted from the backend's own resume point, so the ack
    // names a byte the backend sent rather than one it never had.
    ws.deliverBinary(encodeFrame(SID, new Uint8Array([0x82, 0xac])))
    expect(blocked(client).offset).toBe(4096 + 2)
  })

  it('ignores an exit the previous incarnation sends after the shell came back', async () => {
    const { client, ws } = await connectedSession()
    client.adoptOpen(
      takenBackOpen as never,
      { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
      {
        takenBack: true,
        replayFrom: 7,
      },
    )
    // The OLD shell's end, delivered late (its epoch is the one the interrupt
    // named). It is not this session's end and must not block it again.
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, ...OPEN_IDENTITY, cause: 'interrupted' },
    })
    expect(blocked(client)).toEqual({ protocolBlocked: false, offset: 7 })
  })
})

describe('exit notification', () => {
  it('delivers an interrupted exit for a session the backend lost', async () => {
    const { session, ws } = await connectedSession()
    const exited: string[] = []
    session.onExit((exit) => exited.push(`${exit.sessionId}:${exit.cause}`))

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, cause: 'interrupted' },
    })
    expect(exited).toEqual([`${SID}:interrupted`])
  })

  it('delivers a clean exit with its status', async () => {
    const { session, ws } = await connectedSession()
    const exited: Array<{ sid: string; status?: number }> = []
    session.onExit((exit) =>
      exited.push(
        exit.cause === 'exited'
          ? { sid: exit.sessionId, status: exit.status }
          : { sid: exit.sessionId },
      ),
    )

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, cause: 'exited', status: 42 },
    })
    expect(exited).toEqual([{ sid: SID, status: 42 }])
  })

  // AN EXIT WHOSE CAUSE IS MISSING OR UNKNOWN IS MALFORMED, AND DROPPED
  // (task 5.5). It used to read as a loss, which made the renderer a second
  // owner of a connection fact: it invented `interrupted` for anything it did
  // not recognise, so a malformed notification ended a tab nobody had
  // observed ending. The contract's closed set is the authority, and the
  // backend sends `interrupted` itself when that is what happened.
  it('drops an exit with no cause rather than inventing a loss', async () => {
    const { session, ws } = await connectedSession()
    const exited: string[] = []
    session.onExit((exit) => exited.push(exit.cause))

    ws.deliverText({ jsonrpc: '2.0', method: 'exit', params: { sessionId: SID } })
    expect(exited).toEqual([])
  })

  it('drops an exit whose cause is not in the contract', async () => {
    const { session, ws } = await connectedSession()
    const exited: string[] = []
    session.onExit((exit) => exited.push(exit.cause))

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, cause: 'the-wind' },
    })
    expect(exited).toEqual([])
  })

  it('ignores an exit for another session', async () => {
    const { session, ws } = await connectedSession()
    const exited: string[] = []
    session.onExit((exit) => exited.push(exit.sessionId))

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: OTHER_SID, cause: 'interrupted' },
    })
    expect(exited).toEqual([])
  })

  it('removes the session so no further input is framed after exit', async () => {
    const { session, ws } = await connectedSession()
    session.onExit(() => {})

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, cause: 'interrupted' },
    })

    session.send('echo leak\n')
    expect(ws.binaryFrames()).toHaveLength(0)
  })
})

describe('inputStalled notification', () => {
  it('fires onInputStalled for this session', async () => {
    const { session, ws } = await connectedSession()
    let stalls = 0
    session.onInputStalled(() => stalls++)

    ws.deliverText({ jsonrpc: '2.0', method: 'inputStalled', params: { sessionId: SID } })
    expect(stalls).toBe(1)
  })

  it('ignores a stall reported for another session', async () => {
    const { session, ws } = await connectedSession()
    let stalls = 0
    session.onInputStalled(() => stalls++)

    ws.deliverText({ jsonrpc: '2.0', method: 'inputStalled', params: { sessionId: OTHER_SID } })
    expect(stalls).toBe(0)
  })

  // A stall is not an exit: the channel may start accepting bytes again, and
  // the tab must still be able to send when it does.
  it('leaves the session open and sendable', async () => {
    const { session, ws } = await connectedSession()
    session.onInputStalled(() => {})

    ws.deliverText({ jsonrpc: '2.0', method: 'inputStalled', params: { sessionId: SID } })
    session.send('still here\n')
    expect(ws.binaryFrames()).toHaveLength(1)
  })
})

describe('sendResize', () => {
  it('sends the new grid size for the open session', async () => {
    const { session, ws } = await connectedSession()
    session.sendResize({ cols: 100, rows: 30, xpixel: 0, ypixel: 0 })

    const resize = ws.requests().find((r) => r.method === 'resize')
    expect(resize?.params).toEqual({ sessionId: SID, cols: 100, rows: 30, xpixel: 0, ypixel: 0 })
  })

  // A ZOOM IS A RESIZE (nocx-zg3k3.2.9): a different cell metric at the same
  // cols and rows must still reach the backend, so the dedupe is on the
  // WHOLE report and never on the grid alone. The pair: the same metric
  // twice commits nothing new — the second identical report sends nothing.
  it('sends a zoom at the same grid, and nothing for a repeated metric', async () => {
    const { session, ws } = await connectedSession()
    const resizes = () => ws.requests().filter((r) => r.method === 'resize')

    session.sendResize({ cols: OPEN_COLS, rows: OPEN_ROWS, xpixel: 800, ypixel: 480 })
    expect(resizes()).toHaveLength(1)
    expect(resizes()[0].params).toEqual({
      sessionId: SID,
      cols: OPEN_COLS,
      rows: OPEN_ROWS,
      xpixel: 800,
      ypixel: 480,
    })

    session.sendResize({ cols: OPEN_COLS, rows: OPEN_ROWS, xpixel: 800, ypixel: 480 })
    expect(resizes()).toHaveLength(1)
  })
})

describe('resizeApplied', () => {
  const size = { cols: 100, rows: 30, xpixel: 800, ypixel: 480 }

  it('submits immediately and waits for the backend application receipt', async () => {
    const { client, session, ws } = await connectedSession()
    const settled = vi.fn()
    const pending = session.resizeApplied(size)
    void pending.then(settled)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')
    expect(request?.params).toEqual({ sessionId: SID, ...size })
    await flushMicrotasks()
    expect(settled).not.toHaveBeenCalled()

    ws.deliverText({ jsonrpc: '2.0', id: request!.id, result: {} })
    await expect(pending).resolves.toBe('applied')
    client.close()
  })

  it('shares one pending application receipt without assuming the opening size was applied', async () => {
    const { client, session, ws } = await connectedSession()
    const openingSize = { cols: OPEN_COLS, rows: OPEN_ROWS, xpixel: 0, ypixel: 0 }
    const first = session.resizeApplied(openingSize)
    const second = session.resizeApplied(openingSize)
    const settled = vi.fn()
    void second.then(settled)
    const requests = ws.requests().filter((candidate) => candidate.method === 'resize')
    expect(requests).toHaveLength(1)
    expect(second).toBe(first)
    await flushMicrotasks()
    expect(settled).not.toHaveBeenCalled()
    ws.deliverText({ jsonrpc: '2.0', id: requests[0].id, result: {} })
    await expect(first).resolves.toBe('applied')
    await expect(second).resolves.toBe('applied')
    client.close()
  })

  it('reuses an applied receipt without another resize RPC', async () => {
    const { client, session, ws } = await connectedSession()
    const first = session.resizeApplied(size)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')!
    ws.deliverText({ jsonrpc: '2.0', id: request.id, result: {} })
    await expect(first).resolves.toBe('applied')

    await expect(session.resizeApplied({ ...size })).resolves.toBe('applied')
    expect(session.sendResize(size)).toBe(false)
    expect(ws.requests().filter((candidate) => candidate.method === 'resize')).toHaveLength(1)
    client.close()
  })

  it.each(['cols', 'rows', 'xpixel', 'ypixel'] as const)(
    'waits for a changed %s even after the previous size applied',
    async (dimension) => {
      const { client, session, ws } = await connectedSession()
      const first = session.resizeApplied(size)
      const request = ws.requests().find((candidate) => candidate.method === 'resize')!
      ws.deliverText({ jsonrpc: '2.0', id: request.id, result: {} })
      await expect(first).resolves.toBe('applied')

      const changed = { ...size, [dimension]: size[dimension] + 1 }
      const settled = vi.fn()
      const pending = session.resizeApplied(changed)
      void pending.then(settled)
      const requests = ws.requests().filter((candidate) => candidate.method === 'resize')
      expect(requests).toHaveLength(2)
      expect(requests[1].params).toEqual({ sessionId: SID, ...changed })
      await flushMicrotasks()
      expect(settled).not.toHaveBeenCalled()
      ws.deliverText({ jsonrpc: '2.0', id: requests[1].id, result: {} })
      await expect(pending).resolves.toBe('applied')
      client.close()
    },
  )

  it('cannot reuse an older receipt when a newer report returns to the same geometry', async () => {
    const { client, session, ws } = await connectedSession()
    const first = session.resizeApplied(size)
    const middle = session.resizeApplied({ ...size, cols: 120 })
    const latest = session.resizeApplied(size)
    const requests = ws.requests().filter((candidate) => candidate.method === 'resize')
    expect(requests).toHaveLength(3)
    ws.deliverText({ jsonrpc: '2.0', id: requests[0].id, result: {} })
    await expect(first).resolves.toBe('superseded')
    const settled = vi.fn()
    void latest.then(settled)
    await flushMicrotasks()
    expect(settled).not.toHaveBeenCalled()
    ws.deliverText({ jsonrpc: '2.0', id: requests[2].id, result: {} })
    await expect(latest).resolves.toBe('applied')
    ws.deliverText({ jsonrpc: '2.0', id: requests[1].id, result: {} })
    await expect(middle).resolves.toBe('superseded')
    await expect(session.resizeApplied(size)).resolves.toBe('applied')
    expect(ws.requests().filter((candidate) => candidate.method === 'resize')).toHaveLength(3)
    client.close()
  })

  it('retries an equal report after its receipt was superseded', async () => {
    const { client, session, ws } = await connectedSession()
    const first = session.resizeApplied(size)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')!
    ws.deliverText({
      jsonrpc: '2.0',
      id: request.id,
      error: { code: -32013, message: 'superseded' },
    })
    await expect(first).resolves.toBe('superseded')
    const pending = session.resizeApplied(size)
    const requests = ws.requests().filter((candidate) => candidate.method === 'resize')
    expect(requests).toHaveLength(2)
    ws.deliverText({ jsonrpc: '2.0', id: requests[1].id, result: {} })
    await expect(pending).resolves.toBe('applied')
    client.close()
  })

  it.each(['replaced', 'cancelled by close', 'unrelated wording'])(
    'maps the supersession code to a narrow result regardless of message: %s',
    async (message) => {
      const { client, session, ws } = await connectedSession()
      const pending = session.resizeApplied(size)
      const request = ws.requests().find((candidate) => candidate.method === 'resize')!
      ws.deliverText({ jsonrpc: '2.0', id: request.id, error: { code: -32013, message } })
      await expect(pending).resolves.toBe('superseded')
      client.close()
    },
  )

  it.each([-32603, -32602])(
    'rejects other RPC errors, even with supersession prose: %s',
    async (code) => {
      const { client, session, ws } = await connectedSession()
      const pending = session.resizeApplied(size)
      const request = ws.requests().find((candidate) => candidate.method === 'resize')!
      ws.deliverText({
        jsonrpc: '2.0',
        id: request.id,
        error: { code, message: 'resize superseded', data: { detail: 'failure' } },
      })
      await expect(pending).rejects.toMatchObject({ code, data: { detail: 'failure' } })
      client.close()
    },
  )

  it('rejects non-RPC failures while the socket and session remain live', async () => {
    const { client, session } = await connectedSession()
    const failure = new Error('resize superseded')
    vi.spyOn(client.dispatcher, 'call').mockRejectedValueOnce(failure)
    await expect(session.resizeApplied(size)).rejects.toBe(failure)
    client.close()
  })

  it.each(['close', 'detach'] as const)(
    'returns closed without submitting after session %s',
    async (action) => {
      const { client, session, ws } = await connectedSession()
      session[action]()
      await expect(session.resizeApplied(size)).resolves.toBe('closed')
      expect(ws.requests().filter((candidate) => candidate.method === 'resize')).toHaveLength(0)
      client.close()
    },
  )

  it('returns closed without submitting when the socket is closed', async () => {
    const { client, session, ws } = await connectedSession()
    ws.serverHangsUp()
    await expect(session.resizeApplied(size)).resolves.toBe('closed')
    expect(ws.requests().filter((candidate) => candidate.method === 'resize')).toHaveLength(0)
    client.close()
  })

  it('settles every pending receipt as closed on dispatcher disconnect', async () => {
    const { client, session, ws } = await connectedSession()
    const first = session.resizeApplied(size)
    const second = session.resizeApplied({ ...size, cols: 120 })
    ws.serverHangsUp()
    await expect(first).resolves.toBe('closed')
    await expect(second).resolves.toBe('closed')
    client.close()
  })

  it('returns closed for a failed receipt after the session exits', async () => {
    const { client, session, ws } = await connectedSession()
    const pending = session.resizeApplied(size)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')!
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, ...OPEN_IDENTITY, cause: 'interrupted' },
    })
    ws.deliverText({
      jsonrpc: '2.0',
      id: request.id,
      error: { code: -32602, message: 'the session is no longer attached' },
    })
    await expect(pending).resolves.toBe('closed')
    client.close()
  })

  it('does not report application after its local attachment closes', async () => {
    const { client, session, ws } = await connectedSession()
    const pending = session.resizeApplied(size)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')!
    session.close()
    ws.deliverText({ jsonrpc: '2.0', id: request.id, result: {} })
    await expect(pending).resolves.toBe('closed')
    client.close()
  })

  it('keeps cancellation typed as superseded even after the local session closes', async () => {
    const { client, session, ws } = await connectedSession()
    const pending = session.resizeApplied(size)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')!
    session.close()
    ws.deliverText({
      jsonrpc: '2.0',
      id: request.id,
      error: { code: -32013, message: 'cancelled' },
    })
    await expect(pending).resolves.toBe('superseded')
    client.close()
  })

  it('reuses a fire-and-forget application receipt after its acknowledgement', async () => {
    const { client, session, ws } = await connectedSession()
    expect(session.sendResize(size)).toBe(true)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')!
    ws.deliverText({ jsonrpc: '2.0', id: request.id, result: {} })
    await flushMicrotasks()

    await expect(session.resizeApplied(size)).resolves.toBe('applied')
    expect(ws.requests().filter((candidate) => candidate.method === 'resize')).toHaveLength(1)
    client.close()
  })

  it('a changed fire-and-forget report supersedes an older fence', async () => {
    const { client, session, ws } = await connectedSession()
    const first = session.resizeApplied(size)
    const changed = { ...size, cols: 120 }
    expect(session.sendResize(changed)).toBe(true)
    const pending = session.resizeApplied(changed)
    const requests = ws.requests().filter((candidate) => candidate.method === 'resize')
    expect(requests).toHaveLength(2)
    ws.deliverText({ jsonrpc: '2.0', id: requests[0].id, result: {} })
    await expect(first).resolves.toBe('superseded')
    const settled = vi.fn()
    void pending.then(settled)
    await flushMicrotasks()
    expect(settled).not.toHaveBeenCalled()
    ws.deliverText({ jsonrpc: '2.0', id: requests[1].id, result: {} })
    await expect(pending).resolves.toBe('applied')
    client.close()
  })

  it('does not reuse an applied receipt after the local attachment closes', async () => {
    const { client, session, ws } = await connectedSession()
    const first = session.resizeApplied(size)
    const request = ws.requests().find((candidate) => candidate.method === 'resize')!
    ws.deliverText({ jsonrpc: '2.0', id: request.id, result: {} })
    await expect(first).resolves.toBe('applied')
    session.close()
    await expect(session.resizeApplied(size)).resolves.toBe('closed')
    expect(ws.requests().filter((candidate) => candidate.method === 'resize')).toHaveLength(1)
    client.close()
  })

  it('shares report bookkeeping with sendResize without changing its boolean contract', async () => {
    const { client, session, ws } = await connectedSession()
    expect(session.sendResize(size)).toBe(true)
    const pending = session.resizeApplied(size)
    const requests = ws.requests().filter((candidate) => candidate.method === 'resize')
    expect(requests).toHaveLength(1)
    expect(session.sendResize(size)).toBe(false)
    ws.deliverText({ jsonrpc: '2.0', id: requests[0].id, result: {} })
    await expect(pending).resolves.toBe('applied')
    await expect(session.resizeApplied(size)).resolves.toBe('applied')
    expect(ws.requests().filter((candidate) => candidate.method === 'resize')).toHaveLength(1)
    client.close()
  })
})

describe('close', () => {
  it('tells the server about the session, then forgets it', async () => {
    const { session, ws } = await connectedSession()
    session.close()

    const closeReq = ws.requests().find((r) => r.method === 'close')
    expect(closeReq?.params).toEqual({ sessionId: SID })
  })

  it('sends detach and forgets the local attachment without closing the session', async () => {
    const { session, ws } = await connectedSession()
    session.detach()

    const detachReq = ws.requests().find((r) => r.method === 'detach')
    expect(detachReq?.params).toEqual({ sessionId: SID })
    expect(ws.requests().some((r) => r.method === 'close')).toBe(false)
    expect(() => session.send('still open\n')).not.toThrow()
    expect(ws.binaryFrames()).toHaveLength(0)
  })

  it('closes the WebSocket connection and clears state', async () => {
    const { client, ws } = await connectedSession()
    client.close()

    expect(ws.closeCalled).toBe(true)
    expect(client.connected).toBe(false)
  })

  it('is safe on a client that never connected', () => {
    expect(() => new WSClient(mockDispatcher()).close()).not.toThrow()
  })
})

describe('multi-session', () => {
  it('assigns distinct session-ids for two opens on one connection', async () => {
    const { sessionA, sessionB } = await twoSessions()
    expect(sessionA.sessionId).toBe(SID)
    expect(sessionB.sessionId).toBe(OTHER_SID)
    expect(sessionA.sessionId).not.toBe(sessionB.sessionId)
  })

  it('closing session A leaves session B usable', async () => {
    const { sessionA, sessionB, ws } = await twoSessions()
    sessionA.close()

    sessionB.send('still alive\n')
    expect(ws.binaryFrames()).toHaveLength(1)
    sessionA.send('should not send\n')
    expect(ws.binaryFrames()).toHaveLength(1)
  })

  it('fires onExit only for the session specified in the notification', async () => {
    const { sessionA, sessionB, ws } = await twoSessions()
    const exitedA: string[] = []
    const exitedB: string[] = []
    sessionA.onExit((exit) => exitedA.push(exit.sessionId))
    sessionB.onExit((exit) => exitedB.push(exit.sessionId))

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, cause: 'interrupted' },
    })
    expect(exitedA).toEqual([SID])
    expect(exitedB).toEqual([])
  })

  it('after exit of A, input for A is not framed but B is unaffected', async () => {
    const { sessionA, sessionB, ws } = await twoSessions()
    sessionA.onExit(() => {})

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: SID, cause: 'interrupted' },
    })

    sessionA.send('echo should not send\n')
    expect(ws.binaryFrames()).toHaveLength(0)

    sessionB.send('B alive\n')
    expect(ws.binaryFrames()).toHaveLength(1)
  })
})

// --- offset tracking (AD-9 reconnect client contract) ----------------------

describe('offset tracking', () => {
  it('advances per-session offset by payload byteLength, not decoded string length', async () => {
    const { client, session, ws } = await connectedSession()

    // Expose offset for assertion: read via internal map cast.
    const state = (client as unknown as { sessions: Map<string, { offset: number }> }).sessions
    expect(state.get(session.sessionId)?.offset).toBe(0)

    // Multi-byte runes: '€' is 3 bytes in UTF-8.
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('€')))
    expect(state.get(session.sessionId)?.offset).toBe(3)

    // ASCII: 1 byte per character.
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('abc')))
    expect(state.get(session.sessionId)?.offset).toBe(6)
  })

  it('tracks offset independently across sessions', async () => {
    const { client, sessionA, sessionB, ws } = await twoSessions()
    const state = (client as unknown as { sessions: Map<string, { offset: number }> })
      .sessions as unknown as Map<string, { offset: number }>

    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('aaaa')))
    ws.deliverBinary(encodeFrame(OTHER_SID, new TextEncoder().encode('bb')))

    expect(state.get(sessionA.sessionId)?.offset).toBe(4)
    expect(state.get(sessionB.sessionId)?.offset).toBe(2)
  })
})

// --- ack throttling --------------------------------------------------------

describe('ack throttling', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('sends an ack notification with the correct offset after the throttle interval', async () => {
    const { session, ws } = await connectedSession()

    // Deliver data to trigger ack scheduling.
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('hello')))

    // No ack yet — timer is pending.
    const before = ws.requests().filter((r) => r.method === 'ack')
    expect(before).toHaveLength(0)

    // Advance past the throttle interval.
    vi.advanceTimersByTime(ACK_INTERVAL_MS)

    const acks = ws.requests().filter((r) => r.method === 'ack')
    expect(acks).toHaveLength(1)
    expect(acks[0].params).toEqual({ sessionId: session.sessionId, offset: 5 })
  })

  it('throttles multiple frames into a single ack', async () => {
    const { session, ws } = await connectedSession()

    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('abc')))
    // Only 50ms passed — timer not yet fired.
    vi.advanceTimersByTime(50)
    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('def')))
    vi.advanceTimersByTime(50) // total 100ms — timer fires

    const acks = ws.requests().filter((r) => r.method === 'ack')
    expect(acks).toHaveLength(1)
    // Offset should be the total of both frames.
    expect(acks[0].params).toEqual({ sessionId: session.sessionId, offset: 6 })
  })

  it('does not send an ack when the connection is not open', async () => {
    const { ws } = await connectedSession()

    ws.deliverBinary(encodeFrame(SID, new TextEncoder().encode('data')))

    // Close the WS before the ack timer fires.
    ws.readyState = MockWebSocket.CLOSED

    vi.advanceTimersByTime(ACK_INTERVAL_MS)

    // No ack should have been sent (ws.readyState !== OPEN).
    const acks = ws.requests().filter((r) => r.method === 'ack')
    expect(acks).toHaveLength(0)
  })
})

// --- reconnect and reattach ------------------------------------------------

describe('reconnect and reattach', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  async function connectedSessionWithBackoff(client: WSClient): Promise<{
    session: SessionHandle
    firstWS: MockWebSocket
  }> {
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const opening = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const openID = socket().requests()[0].id
    socket().deliverText({
      jsonrpc: '2.0',
      id: openID,
      result: { sessionId: SID, ...OPEN_IDENTITY },
    })
    const session = await opening
    return { session, firstWS: socket() }
  }

  it('retries with exponential backoff on unexpected socket drop', async () => {
    const client = new WSClient(mockDispatcher())
    const { firstWS } = await connectedSessionWithBackoff(client)

    // Connection drops unexpectedly.
    firstWS.serverHangsUp()
    expect(client.reconnectPending).toBe(true)

    // Advance just past the first backoff window. 475ms > 250+125(max jitter).
    vi.advanceTimersByTime(475)
    await Promise.resolve()

    // The reconnect attempt creates a new WebSocket. Accept it.
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()

    // Flush microtasks so _tryReconnect's continuation resets backoff.
    await Promise.resolve()

    // After a successful reconnect, backoff resets to initial value.
    expect(client.backoffMs).toBe(250)
    expect(client.connected).toBe(true)
  })

  it('stops retrying when close() is called deliberately', async () => {
    const client = new WSClient(mockDispatcher())
    const { firstWS } = await connectedSessionWithBackoff(client)

    firstWS.serverHangsUp()
    expect(client.reconnectPending).toBe(true)

    // Deliberate close must cancel the pending reconnect.
    client.close()
    expect(client.reconnectPending).toBe(false)

    // Advance well past any backoff — no reconnect should fire.
    vi.advanceTimersByTime(10000)
    // The original instance should still be the last (no new WS created).
    expect(MockWebSocket.last).toBe(firstWS)
  })

  it('sends attach for each known session after reconnect', async () => {
    const client = new WSClient(mockDispatcher())
    const { firstWS } = await connectedSessionWithBackoff(client)

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()

    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(1)
    // The identity rides every attach: a claim names a session completely,
    // so a backend that has restarted refuses it as a stale binding rather
    // than as an unknown id (nocx-oevq4).
    //
    // And so does the geometry this client last reported — here the one it
    // opened at, because nothing has resized since. The backend returns a
    // session to its named default the moment its last client detaches
    // (nocx-eidfb.2), so an attach that carried no size would leave this
    // window's terminal running at 80x24 after every reconnect.
    expect(attaches[0].params).toEqual({
      sessionId: SID,
      offset: 0,
      ...OPEN_IDENTITY,
      cols: OPEN_COLS,
      rows: OPEN_ROWS,
      xpixel: 0,
      ypixel: 0,
    })
  })

  // THE SEAM A PERSON REACHES. A window that has been resized loses its
  // socket and gets it back, and the terminal comes back the size the window
  // is — not the size it was opened at, and not the backend's 80x24 default.
  //
  // The default is the trap this test exists for: the backend returns a
  // session to it the moment its last client detaches (nocx-eidfb.2), which
  // is exactly what a dropped socket looks like from the other end. Only the
  // attach can undo that, so only the attach carrying the size makes a
  // reconnect invisible to the user.
  it('reattaches at the size this client last reported, not the one it opened at', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)

    session.sendResize({ cols: 132, rows: 43, xpixel: 1056, ypixel: 688 })

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()

    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(1)
    expect(attaches[0].params).toMatchObject({ cols: 132, rows: 43, xpixel: 1056, ypixel: 688 })
  })

  it('reattaches with the receipt path report even when its socket drops before application', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)
    const size = { cols: 132, rows: 43, xpixel: 1056, ypixel: 688 }
    const pending = session.resizeApplied(size)
    // The caller may reuse its measurement object; the reconnect report must
    // retain what was actually sent, not the next measurement.
    size.cols = 160
    firstWS.serverHangsUp()
    await expect(pending).resolves.toBe('closed')
    vi.advanceTimersByTime(475)
    await Promise.resolve()

    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()
    const attach = reconnectedWS.requests().find((request) => request.method === 'attach')!
    expect(attach.params).toMatchObject({ cols: 132, rows: 43, xpixel: 1056, ypixel: 688 })
    client.close()
  })

  it('sends attach with the last received byte offset', async () => {
    const client = new WSClient(mockDispatcher())
    const { firstWS } = await connectedSessionWithBackoff(client)

    firstWS.deliverBinary(encodeFrame(SID, new TextEncoder().encode('12345')))
    const state = (client as unknown as { sessions: Map<string, { offset: number }> })
      .sessions as unknown as Map<string, { offset: number }>
    expect(state.get(SID)?.offset).toBe(5)

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(1)
    expect(attaches[0].params).toEqual({
      sessionId: SID,
      offset: 5,
      ...OPEN_IDENTITY,
      cols: OPEN_COLS,
      rows: OPEN_ROWS,
      xpixel: 0,
      ypixel: 0,
    })
  })

  it('continues without resetting on resumed response', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)

    let resetFired = false
    session.onReset(() => {
      resetFired = true
    })

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(1)
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: attaches[0].id,
      result: { resumed: true, from: 5 },
    })

    expect(resetFired).toBe(false)
  })

  it('fires reset callback on reset response', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)

    let resetFired = false
    session.onReset(() => {
      resetFired = true
    })

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(1)
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: attaches[0].id,
      result: { reset: true, from: 100 },
    })
    await Promise.resolve()

    expect(resetFired).toBe(true)
  })

  it('keeps raw output byte-only while screen frames and effects survive reconnect', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)
    // No raw-output consumer exists, including while a pane is mounting.
    const chunk = new Uint8Array(64 * 1024).fill(0x61)
    for (let i = 0; i < 128; i++) firstWS.deliverBinary(encodeFrame(SID, chunk))
    vi.advanceTimersByTime(ACK_INTERVAL_MS)
    const offset = chunk.byteLength * 128
    expect(
      firstWS
        .requests()
        .filter((r) => r.method === 'ack')
        .pop()?.params,
    ).toEqual({
      sessionId: SID,
      offset,
    })
    const frames: unknown[] = []
    const effects: SessionEffect[] = []
    session.onScreenFrame((frame) => frames.push(frame))
    session.onEffect((effect) => effects.push(effect))
    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    const attach = reconnectedWS.requests().find((r) => r.method === 'attach')!
    expect(attach.params?.offset).toBe(offset)
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: attach.id,
      result: { reset: false, from: offset },
    })
    await flushMicrotasks()
    reconnectedWS.deliverBinary(
      encodeFrame(SID, new TextEncoder().encode('{"revision":9}'), MSG_TYPE_METADATA),
    )
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      method: 'session.effect',
      params: { sessionId: SID, generation: '1', effectId: '1', kind: 'bell', title: '', body: '' },
    })
    reconnectedWS.deliverBinary(encodeFrame(SID, new Uint8Array([0xe2, 0x82, 0xac])))
    vi.advanceTimersByTime(ACK_INTERVAL_MS)
    expect(frames).toEqual([{ revision: 9 }])
    expect(effects).toHaveLength(1)
    expect(
      reconnectedWS
        .requests()
        .filter((r) => r.method === 'ack')
        .pop()?.params,
    ).toEqual({
      sessionId: SID,
      offset: offset + 3,
    })
    client.close()
  })

  it('updates offset from reset response', async () => {
    const client = new WSClient(mockDispatcher())
    const { firstWS } = await connectedSessionWithBackoff(client)

    const state = (client as unknown as { sessions: Map<string, { offset: number }> })
      .sessions as unknown as Map<string, { offset: number }>

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(1)
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: attaches[0].id,
      result: { reset: true, from: 99 },
    })
    await Promise.resolve()

    expect(state.get(SID)?.offset).toBe(99)
  })

  it.each([
    {
      code: -32000,
      message: 'session output gap history exceeded 128 ranges; cannot safely attach',
    },
    { code: -32602, message: 'Invalid params' },
    { code: -32000, message: 'unknown session', data: { reason: 'unknown-session' } },
  ])('retains a session after an inconclusive attach refusal ($message)', async (error) => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)
    const exits = vi.fn()
    const errors = vi.fn()
    const reports: { resumed: number; lost: number }[] = []
    session.onExit(exits)
    session.onAttachment((state) => {
      if (state.kind === 'unavailable') errors(state.message)
    })
    client.onReconnectResult((report) => reports.push(report))
    firstWS.deliverBinary(encodeFrame(SID, new Uint8Array(7)))
    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const refusedWS = socket()
    refusedWS.serverAccepts()
    const attach = refusedWS.requests().find((r) => r.method === 'attach')!
    refusedWS.deliverText({ jsonrpc: '2.0', id: attach.id, error })
    for (let i = 0; i < 5; i++) await Promise.resolve()
    expect(exits).not.toHaveBeenCalled()
    expect(errors).toHaveBeenCalledTimes(1)
    expect(reports[reports.length - 1]).toEqual({ resumed: 0, lost: 0 })
    expect(refusedWS.requests().filter((r) => r.method === 'attach')).toHaveLength(1)
    expect(refusedWS.requests().some((r) => r.method === 'open')).toBe(false)

    // The existing socket reconnect owner, not a second client retry loop,
    // recovers the same handle and cursor on its next connection.
    refusedWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const recoveredWS = socket()
    recoveredWS.serverAccepts()
    const retry = recoveredWS.requests().find((r) => r.method === 'attach')!
    expect(retry.params).toMatchObject({ sessionId: SID, offset: 7, ...OPEN_IDENTITY })
    recoveredWS.deliverText({
      jsonrpc: '2.0',
      id: retry.id,
      result: { resumed: true, reset: false, from: 7 },
    })
    await flushMicrotasks()
    const frames = vi.fn()
    session.onScreenFrame(frames)
    recoveredWS.deliverBinary(
      encodeFrame(SID, new TextEncoder().encode('{"revision":2}'), MSG_TYPE_METADATA),
    )
    expect(frames).toHaveBeenCalledWith({ revision: 2 })
    expect(exits).not.toHaveBeenCalled()
    client.close()
  })

  it('retains the session when the socket drops during its attach', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)
    const exits = vi.fn()
    session.onExit(exits)
    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    socket().serverAccepts()
    expect(
      socket()
        .requests()
        .filter((r) => r.method === 'attach'),
    ).toHaveLength(1)
    socket().serverHangsUp()
    await flushMicrotasks()
    expect(exits).not.toHaveBeenCalled()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    socket().serverAccepts()
    expect(
      socket()
        .requests()
        .filter((r) => r.method === 'attach'),
    ).toHaveLength(1)
    client.close()
  })

  it.each(['sessions.live', 'attach'] as const)(
    'does not lose a foreign-bound session when its %s recovery request fails',
    async (failedMethod) => {
      const client = new WSClient(mockDispatcher())
      const { session, firstWS } = await connectedSessionWithBackoff(client)
      const exits = vi.fn()
      const errors = vi.fn()
      session.onExit(exits)
      session.onAttachment((state) => {
        if (state.kind === 'unavailable') errors(state.message)
      })
      firstWS.serverHangsUp()
      vi.advanceTimersByTime(475)
      await Promise.resolve()
      const ws = socket()
      ws.serverAccepts()
      const attach = ws.requests().find((r) => r.method === 'attach')!
      ws.deliverText({
        jsonrpc: '2.0',
        id: attach.id,
        error: { code: -32602, message: 'foreign binding', data: { reason: 'foreign-instance' } },
      })
      await flushMicrotasks()
      const listing = ws.requests().find((r) => r.method === 'sessions.live')!
      if (failedMethod === 'sessions.live') {
        ws.deliverText({
          jsonrpc: '2.0',
          id: listing.id,
          error: { code: -32000, message: 'temporarily unavailable' },
        })
      } else {
        ws.deliverText({
          jsonrpc: '2.0',
          id: listing.id,
          result: {
            sessions: [
              {
                sessionId: SID,
                instanceId: READOPTED_INSTANCE,
                sessionEpoch: 1,
                paneId: 'pane-1',
                replayFrom: 512,
                attached: false,
              },
            ],
          },
        })
        await flushMicrotasks()
        const reclaim = ws.requests().filter((r) => r.method === 'attach')[1]
        ws.deliverText({
          jsonrpc: '2.0',
          id: reclaim.id,
          error: { code: -32000, message: 'replay temporarily unavailable' },
        })
      }
      for (let i = 0; i < 5; i++) await Promise.resolve()
      expect(exits).not.toHaveBeenCalled()
      expect(errors).toHaveBeenCalledTimes(1)
      expect(ws.requests().some((r) => r.method === 'open')).toBe(false)
      ws.serverHangsUp()
      vi.advanceTimersByTime(475)
      await Promise.resolve()
      socket().serverAccepts()
      expect(
        socket()
          .requests()
          .find((r) => r.method === 'attach')?.params,
      ).toMatchObject({
        sessionId: SID,
        ...OPEN_IDENTITY,
      })
      client.close()
    },
  )

  it('an authoritative absent session delivers a loss, never a clean exit', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)

    const exits: Array<{ sid: string; cause: string }> = []
    session.onExit((exit) => exits.push({ sid: exit.sessionId, cause: exit.cause }))

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()

    // Flush _tryReconnect's microtask continuation (sends attaches).
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(1)

    // Deliver the error response. handleControlMessage calls reject()
    // which schedules the Promise rejection chain as microtasks:
    //   P1 reject → P2 (then) reject → P3 (catch) handler
    // Each step is one microtask tick.
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: attaches[0].id,
      error: { code: -32602, message: 'unknown sessionId', data: { reason: 'unknown-session' } },
    })

    await Promise.resolve() // P1 rejection → P2 rejection
    await Promise.resolve() // P2 rejection → catch handler fires
    // NO LOSS IS MINTED HERE (task 5.5). Whether the connection is gone is
    // pane.connection's answer, and a claim refusal is not that answer: the
    // renderer used to turn it into an `interrupted` exit, which made it a
    // second owner of the fact. What this layer does is mark the binding
    // unavailable and let the connection owner say the rest.
    expect(exits).toEqual([])
  })

  // THE COORDINATOR THIS CLIENT IS BOUND TO CAN BE REPLACED UNDER IT
  // (nocx-xn63t.6.33). A session's identity is (instanceId, sessionEpoch) and
  // the instance is minted per coordinator start, so every binding this window
  // holds names an instance the replacement does not have — and the claim is
  // refused, correctly (AD-7, ws_reclaim.go's judgeClaim). What must not follow
  // is a tab marked lost over a session that is still running: the helper kept
  // it, the replacement re-adopted it, and it is held under the identity
  // `sessions.live` reports. So the refusal that says "not my instance" is
  // answered by asking that list and claiming again — the SAME answer a window
  // with no memory reasons from at boot.
  it('re-claims a re-adopted session under the identity the replacement reports', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)

    const exits: string[] = []
    session.onExit((exit) => exits.push(exit.cause))

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const stale = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(stale).toHaveLength(1)
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: stale[0].id,
      error: {
        code: -32602,
        message: 'Invalid params: the claim names a different backend instance',
        data: { reason: 'foreign-instance' },
      },
    })
    for (let i = 0; i < 5; i++) await Promise.resolve()

    const listing = reconnectedWS.requests().filter((r) => r.method === 'sessions.live')
    expect(listing).toHaveLength(1)
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: listing[0].id,
      result: {
        sessions: [
          {
            sessionId: SID,
            instanceId: READOPTED_INSTANCE,
            sessionEpoch: 1,
            paneId: 'pane-1',
            replayFrom: 512,
            attached: false,
          },
        ],
      },
    })
    for (let i = 0; i < 5; i++) await Promise.resolve()

    // The claim names the REPLACEMENT's incarnation, and it starts where THAT
    // ring's replay starts: the offset this client last acked is a position in
    // a ring that died with the coordinator it belonged to (AD-9 is continuous
    // within one incarnation, never across two).
    const claims = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(claims).toHaveLength(2)
    // backendInstanceId must already reflect the replacement backend BEFORE
    // attach finishes so ConnectionStore resets its per-backend epoch guard
    // ahead of the replayed pane.connection frame.
    expect(client.backendInstanceId()).toBe(READOPTED_INSTANCE)
    expect(claims[1].params).toEqual({
      sessionId: SID,
      offset: 512,
      instanceId: READOPTED_INSTANCE,
      sessionEpoch: 1,
      cols: OPEN_COLS,
      rows: OPEN_ROWS,
      xpixel: 0,
      ypixel: 0,
    })
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: claims[1].id,
      result: { resumed: false, reset: true, from: 512 },
    })
    for (let i = 0; i < 5; i++) await Promise.resolve()

    // The pane is NOT marked lost: the session is this client's again, under
    // the incarnation the backend is actually holding it under.
    expect(exits).toEqual([])
  })

  it('marks the session lost when the replacement does not hold it', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)

    const exits: string[] = []
    session.onExit((exit) => exits.push(exit.cause))

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const stale = reconnectedWS.requests().filter((r) => r.method === 'attach')
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: stale[0].id,
      error: {
        code: -32602,
        message: 'Invalid params: the claim names a different backend instance',
        data: { reason: 'foreign-instance' },
      },
    })
    for (let i = 0; i < 5; i++) await Promise.resolve()

    const listing = reconnectedWS.requests().filter((r) => r.method === 'sessions.live')
    expect(listing).toHaveLength(1)
    reconnectedWS.deliverText({ jsonrpc: '2.0', id: listing[0].id, result: { sessions: [] } })
    for (let i = 0; i < 5; i++) await Promise.resolve()

    expect(reconnectedWS.requests().filter((r) => r.method === 'attach')).toHaveLength(1)
    // A session the replacement really does not hold ends this binding, but
    // the LOSS is the connection owner's to report (task 5.5); this layer
    // mints nothing.
    expect(exits).toEqual([])
  })

  it('answers a refusal that is not a foreign binding without asking what is live', async () => {
    const client = new WSClient(mockDispatcher())
    const { session, firstWS } = await connectedSessionWithBackoff(client)

    const exits: string[] = []
    session.onExit((exit) => exits.push(exit.cause))

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const stale = reconnectedWS.requests().filter((r) => r.method === 'attach')
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: stale[0].id,
      error: {
        code: -32602,
        message: 'Invalid params: unknown sessionId',
        data: { reason: 'unknown-session' },
      },
    })
    for (let i = 0; i < 5; i++) await Promise.resolve()

    // This backend holds the session or it does not, and it has just said which:
    // there is no second incarnation to claim under, so the list is not asked.
    // The answer is the binding's, not a loss the renderer invents.
    expect(reconnectedWS.requests().filter((r) => r.method === 'sessions.live')).toHaveLength(0)
    expect(exits).toEqual([])
  })

  it('sends attach for multiple sessions on reconnect', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const openingA = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const openIdA = socket()
      .requests()
      .find((r) => r.method === 'open')!.id!
    socket().deliverText({
      jsonrpc: '2.0',
      id: openIdA,
      result: { sessionId: SID, ...OPEN_IDENTITY },
    })
    await openingA

    const openingB = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const reqsAfterB = socket().requests()
    const openIdB = reqsAfterB.find((r) => r.method === 'open' && r.id !== openIdA)!.id!
    socket().deliverText({
      jsonrpc: '2.0',
      id: openIdB,
      result: { sessionId: OTHER_SID, ...OPEN_IDENTITY },
    })
    await openingB

    const firstWS = socket()
    firstWS.deliverBinary(encodeFrame(SID, new TextEncoder().encode('AAAA')))
    firstWS.deliverBinary(encodeFrame(OTHER_SID, new TextEncoder().encode('BB')))

    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(2)

    const offsets = new Map(attaches.map((a) => [a.params?.sessionId, a.params?.offset]))
    expect(offsets.get(SID)).toBe(4)
    expect(offsets.get(OTHER_SID)).toBe(2)
  })

  it('reports the aggregate reattach outcome once every attach has settled', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()

    const openingA = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const openIdA = socket()
      .requests()
      .find((r) => r.method === 'open')!.id!
    socket().deliverText({
      jsonrpc: '2.0',
      id: openIdA,
      result: { sessionId: SID, ...OPEN_IDENTITY },
    })
    await openingA

    const openingB = client.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
    const reqsAfterB = socket().requests()
    const openIdB = reqsAfterB.find((r) => r.method === 'open' && r.id !== openIdA)!.id!
    socket().deliverText({
      jsonrpc: '2.0',
      id: openIdB,
      result: { sessionId: OTHER_SID, ...OPEN_IDENTITY },
    })
    await openingB

    const reports: { resumed: number; lost: number }[] = []
    client.onReconnectResult((r) => reports.push(r))

    const firstWS = socket()
    firstWS.serverHangsUp()
    vi.advanceTimersByTime(475)
    await Promise.resolve()
    const reconnectedWS = socket()
    reconnectedWS.serverAccepts()
    await Promise.resolve()

    const attaches = reconnectedWS.requests().filter((r) => r.method === 'attach')
    expect(attaches).toHaveLength(2)
    const bySession = new Map(attaches.map((a) => [a.params?.sessionId, a.id]))
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: bySession.get(SID),
      result: { reset: false },
    })
    reconnectedWS.deliverText({
      jsonrpc: '2.0',
      id: bySession.get(OTHER_SID),
      error: { code: -32602, message: 'unknown session', data: { reason: 'unknown-session' } },
    })
    // The aggregate chain: attach rejection → catch → Promise.all → report.
    for (let i = 0; i < 5; i++) {
      await Promise.resolve()
    }

    expect(reports).toEqual([{ resumed: 1, lost: 0 }])
  })
})

// The reachability axis (nocx-iarf9). The renderer's half of the rule the
// backend's record keeps: an observation is about one incarnation, and only a
// newer one may replace what is already believed.
describe('session.observationChanged notification', () => {
  const observation = (over: Record<string, unknown> = {}) => ({
    jsonrpc: '2.0',
    method: 'session.observationChanged',
    params: {
      sessionId: SID,
      ...OPEN_IDENTITY,
      agent: 'claude',
      state: 'free_text',
      progress: 'moving',
      ...over,
    },
  })

  it('delivers what the driver said about this pane', async () => {
    const { session, ws } = await connectedSession()
    const seen: string[] = []
    session.onObservation((o) => seen.push(`${o.agent}:${o.state}`))

    ws.deliverText(observation())
    ws.deliverText(observation({ state: 'permission_choice' }))

    expect(seen).toEqual(['claude:free_text', 'claude:permission_choice'])
  })

  // A report naming another incarnation is about a different session that
  // merely shares the id (nocx-3oupk) — and applying it would let a pane from
  // a previous backend instance decide what this tab shows.
  it('refuses a report from another incarnation or another session', async () => {
    const { session, ws } = await connectedSession()
    const seen: string[] = []
    session.onObservation((o) => seen.push(o.state))

    ws.deliverText(observation({ instanceId: '00000000000000000000000000000000' }))
    ws.deliverText(observation({ sessionEpoch: 99 }))
    ws.deliverText(observation({ sessionId: OTHER_SID }))

    expect(seen).toEqual([])
  })

  // The set is CLOSED. A value nobody wrote a branch for would reach the
  // indicator and land in whichever branch was written last — and every
  // consumer treats what it cannot read as busy, which only works if what it
  // cannot read never gets through.
  it('refuses a state that is not in the closed set', async () => {
    const { session, ws } = await connectedSession()
    const seen: string[] = []
    session.onObservation((o) => seen.push(o.state))

    ws.deliverText(observation({ state: 'busy' }))
    ws.deliverText(observation({ state: '' }))
    ws.deliverText(observation({ state: 42 }))
    ws.deliverText(observation({ agent: '' }))
    ws.deliverText(observation({ agent: 7 }))

    expect(seen).toEqual([])
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// Reclaiming a live session (nocx-oevq4, the nocx-server design D5 and D8):
// the window that has just started holds nothing, so it asks.
// ═══════════════════════════════════════════════════════════════════════════

// WHICH FAILED CLAIM IS A VERDICT (nocx-3an1s.1.5). Only the backend's
// `unknown-session` says the shell is gone; everything else — a saturated
// control plane, a dropped socket, a refused replay — is a question that was
// not answered, and a caller that reads it as absence opens a second shell
// over a process that is still running.
describe('a failed claim and what it proves', () => {
  it('treats only the backend\u2019s unknown-session refusal as absence', () => {
    expect(
      isProvenSessionAbsence(
        new RpcError('unknown session', -32602, { reason: 'unknown-session' }),
      ),
    ).toBe(true)
    expect(
      isProvenSessionAbsence(
        new RpcError('The call did not start', -32005, { reason: 'not-started' }),
      ),
    ).toBe(false)
    expect(
      isProvenSessionAbsence(
        new RpcError('unknown session', -32603, { reason: 'unknown-session' }),
      ),
    ).toBe(false)
    expect(isProvenSessionAbsence(new RpcError('no reason', -32602))).toBe(false)
    expect(isProvenSessionAbsence(new Error('ws closed'))).toBe(false)
  })
})

describe('reclaiming a live session', () => {
  const PANE = '0198f2b0-0000-7000-8000-0000000000c3'

  function liveEntry(over: Record<string, unknown> = {}) {
    return {
      sessionId: SID,
      instanceId: OPEN_IDENTITY.instanceId,
      sessionEpoch: OPEN_IDENTITY.sessionEpoch,
      paneId: PANE,
      replayFrom: 0,
      attached: false,
      ...over,
    }
  }

  async function freshClient(): Promise<{ client: WSClient; ws: MockWebSocket }> {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    socket().serverAccepts()
    return { client, ws: socket() }
  }

  function answerLast(ws: MockWebSocket, method: string, result: unknown): void {
    const req = ws
      .requests()
      .filter((r) => r.method === method)
      .pop()
    ws.deliverText({ jsonrpc: '2.0', id: req?.id, result })
  }

  async function settle(): Promise<void> {
    for (let i = 0; i < 20; i++) await Promise.resolve()
  }

  async function answerRecoveryStatus(
    ws: MockWebSocket,
    over: Partial<{ produced: number; gaps: unknown[] }> = {},
  ): Promise<void> {
    answerLast(ws, 'session.recoveryStatus', {
      sessionId: SID,
      produced: over.produced ?? 0,
      gaps: over.gaps ?? [],
    })
    await settle()
  }

  async function refuseRecoveryStatus(ws: MockWebSocket): Promise<void> {
    const request = ws
      .requests()
      .filter((r) => r.method === 'session.recoveryStatus')
      .pop()
    ws.deliverText({
      jsonrpc: '2.0',
      id: request?.id,
      error: { code: -32601, message: 'session recovery status unavailable' },
    })
    await settle()
  }

  // The recording's own revision of what it still holds (nocx-zg3k3.14.24):
  // the reclaim's answer is read before the attach, while the recording is
  // still catching up, so the same session later reports a larger hole. The
  // handle is where that fact lives, because the handle is what made the
  // read; a surface that re-reads `recovered` then states the ledger's number.
  it('replaces what a reclaim recovered when the recording reports its own revision', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry({ replayFrom: 5_000 }))
    await answerRecoveryStatus(ws, {
      produced: 4_000,
      gaps: [{ start: 0, end: 1_000, reason: 'cap' }],
    })
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 5_000 })
    const session = await reclaiming
    expect(session.recovered?.gaps).toEqual([
      { start: 0, end: 1_000, reason: 'cap' },
      { start: 4_000, end: 5_000, reason: 'unrecorded' },
    ])

    const revisions: (SessionRecovery | null)[] = []
    session.onRecoveryChanged(() => revisions.push(session.recovered))

    ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.recoveryChanged',
      params: {
        sessionId: SID,
        produced: 9_000,
        gaps: [{ start: 0, end: 8_000, reason: 'cap' }],
      },
    })

    // The ledger's ranges REPLACE the reclaim's — and the stretch nothing
    // kept, which only this handle could derive, survives: the reclaim's own
    // answer is not the whole account.
    expect(revisions).toEqual([
      {
        produced: 9_000,
        gaps: [
          { start: 0, end: 8_000, reason: 'cap' },
          { start: 4_000, end: 5_000, reason: 'unrecorded' },
        ],
        statusUnavailable: false,
      },
    ])
    expect(session.recovered?.produced).toBe(9_000)

    // AND A PANE THAT SUBSCRIBES LATER IS TOLD THE LATEST ONE. The revision
    // that matters most is the one that lands between the reclaim and the
    // mount — the recorder's catch-up is exactly when revisions happen — so
    // registration delivers what is already in hand rather than waiting for
    // the next one.
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.recoveryChanged',
      params: {
        sessionId: SID,
        produced: 12_000,
        gaps: [{ start: 0, end: 11_000, reason: 'cap' }],
      },
    })
    const late: (SessionRecovery | null)[] = []
    session.onRecoveryChanged(() => late.push(session.recovered))
    expect(late.map((recovered) => recovered?.produced)).toEqual([12_000])
  })

  it("keeps a session's integration fact when the same session is claimed again", async () => {
    const { client, ws } = await freshClient()
    const firstClaim = client.reclaimSession(liveEntry({ replayFrom: 5_000 }))
    await answerRecoveryStatus(ws, { produced: 5_000 })
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 5_000 })
    await firstClaim

    const fact: SessionIntegrationChanged = {
      sessionId: SID,
      ...OPEN_IDENTITY,
      status: 'integrated',
      shell: '/bin/bash',
    }
    ws.deliverText({ jsonrpc: '2.0', method: 'session.integrationChanged', params: fact })

    // The pane observes the replacement through pane.connection and claims it;
    // the claim registers the session a second time. The fact that arrived in
    // between is the one the pane must still read.
    const secondClaim = client.reclaimSession(liveEntry({ replayFrom: 5_000 }))
    await answerRecoveryStatus(ws, { produced: 5_000 })
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 5_000 })
    const second = await secondClaim

    const seen: SessionIntegrationChanged[] = []
    second.onIntegrationChanged((received) => seen.push(received))
    expect(seen).toEqual([fact])
  })

  it('asks the backend what is live instead of its own memory', async () => {
    const { client, ws } = await freshClient()
    const listing = client.listLiveSessions()
    answerLast(ws, 'sessions.live', { sessions: [liveEntry({ replayFrom: 42 })] })
    const live = await listing
    expect(live).toHaveLength(1)
    expect(live[0].paneId).toBe(PANE)
    expect(live[0].replayFrom).toBe(42)
  })

  it('reads metadata and attaches at the later recovery or live-ring frontier', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry({ replayFrom: 4 }))
    const statusRequest = ws
      .requests()
      .filter((r) => r.method === 'session.recoveryStatus')
      .pop()
    expect(statusRequest?.params).toEqual({
      sessionId: SID,
      instanceId: OPEN_IDENTITY.instanceId,
      sessionEpoch: OPEN_IDENTITY.sessionEpoch,
    })
    await answerRecoveryStatus(ws, { produced: 15 })
    const attach = ws
      .requests()
      .filter((r) => r.method === 'attach')
      .pop()
    expect(attach?.params).toEqual({
      sessionId: SID,
      offset: 15,
      instanceId: OPEN_IDENTITY.instanceId,
      sessionEpoch: OPEN_IDENTITY.sessionEpoch,
    })
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 15 })
    const session = await reclaiming
    expect(session.recovered).toEqual({ produced: 15, gaps: [], statusUnavailable: false })
  })

  it('names the unrecorded stretch when the live ring passed the recording frontier', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry({ replayFrom: 500 }))
    await answerRecoveryStatus(ws, { produced: 4 })
    const attach = ws
      .requests()
      .filter((r) => r.method === 'attach')
      .pop()
    expect((attach?.params as { offset: number }).offset).toBe(500)
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 500 })
    const session = await reclaiming
    expect(session.recovered).toEqual({
      produced: 4,
      gaps: [{ start: 4, end: 500, reason: 'unrecorded' }],
      statusUnavailable: false,
    })
  })

  it('carries durable gap metadata without reading or replaying bytes', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry())
    await answerRecoveryStatus(ws, {
      produced: 904,
      gaps: [{ start: 4, end: 900, reason: 'cap' }],
    })
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 904 })
    const session = await reclaiming
    expect(session.recovered).toEqual({
      produced: 904,
      gaps: [{ start: 4, end: 900, reason: 'cap' }],
      statusUnavailable: false,
    })
    expect(ws.requests().some((r) => r.method === 'session.output')).toBe(false)
  })

  it('claims the session even when recovery metadata is unavailable', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry({ replayFrom: 7 }))
    await refuseRecoveryStatus(ws)
    const attach = ws
      .requests()
      .filter((r) => r.method === 'attach')
      .pop()
    expect((attach?.params as { offset: number }).offset).toBe(7)
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 7 })
    const session = await reclaiming
    expect(session.sessionId).toBe(SID)
    expect(session.recovered).toEqual({ produced: 7, gaps: [], statusUnavailable: true })
  })

  it('reads awaitsIntegration from the attach acknowledgement', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry({ replayFrom: 42 }))
    await answerRecoveryStatus(ws)
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 42, awaitsIntegration: true })
    const session = await reclaiming
    expect(session.awaitsIntegration).toBe(true)
  })

  it('delivers live screen frames after it holds the session', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry({ replayFrom: 8 }))
    await answerRecoveryStatus(ws, { produced: 8 })
    answerLast(ws, 'attach', { resumed: true, reset: false, from: 8 })
    const session = await reclaiming
    const seen: unknown[] = []
    session.onScreenFrame((frame) => seen.push(frame))
    ws.deliverBinary(
      encodeFrame(SID, new TextEncoder().encode('{"revision":3}'), MSG_TYPE_METADATA),
    )
    expect(seen).toEqual([{ revision: 3 }])
  })

  it('holds nothing when the claim is refused', async () => {
    const { client, ws } = await freshClient()
    const reclaiming = client.reclaimSession(liveEntry())
    await answerRecoveryStatus(ws)
    const attach = ws
      .requests()
      .filter((r) => r.method === 'attach')
      .pop()
    ws.deliverText({
      jsonrpc: '2.0',
      id: attach?.id,
      error: { code: -32001, message: 'session no longer exists' },
    })
    await expect(reclaiming).rejects.toThrow('session no longer exists')
    expect((client as unknown as { sessions: Map<string, unknown> }).sessions.has(SID)).toBe(false)
  })
})

describe('session.displaced notification', () => {
  function displaced(over: Record<string, unknown> = {}) {
    return {
      jsonrpc: '2.0',
      method: 'session.displaced',
      params: { sessionId: SID, ...OPEN_IDENTITY, ...over },
    }
  }

  it('tells the subscriber the session was taken', async () => {
    const { client, ws } = await connectedSession()
    const seen: string[] = []
    client.onSessionDisplaced((d) => seen.push(d.sessionId))

    ws.deliverText(displaced())

    expect(seen).toEqual([SID])
  })

  // Being told is half of it. A client that goes on sending into a session it
  // no longer holds is the surface still advertising what it cannot deliver.
  it('stops holding the session: no input, and no reattach on reconnect', async () => {
    const { client, ws } = await connectedSession()
    client.onSessionDisplaced(() => undefined)

    ws.deliverText(displaced())

    const sent = ws.sent.length
    client.sendToSession(SID, 'x')
    expect(ws.sent.length).toBe(sent)

    ws.serverHangsUp()
    client.dispatcher.retryNow()
    await Promise.resolve()
    socket().serverAccepts()
    expect(
      socket()
        .requests()
        .filter((r) => r.method === 'attach'),
    ).toHaveLength(0)
  })

  it('refuses a notification for another session or another incarnation', async () => {
    const { client, ws } = await connectedSession()
    const seen: string[] = []
    client.onSessionDisplaced((d) => seen.push(d.sessionId))

    ws.deliverText(displaced({ sessionId: OTHER_SID }))
    ws.deliverText(displaced({ instanceId: '00000000000000000000000000000000' }))
    ws.deliverText(displaced({ sessionEpoch: 99 }))

    expect(seen).toEqual([])
    // And the session this client DOES hold is untouched by any of them.
    const sent = ws.sent.length
    client.sendToSession(SID, 'x')
    expect(ws.sent.length).toBe(sent + 1)
  })
})

describe('session.effect notification', () => {
  const effect = (over: Record<string, unknown> = {}) => ({
    jsonrpc: '2.0',
    method: 'session.effect',
    params: {
      sessionId: SID,
      generation: '4',
      effectId: '7',
      kind: 'clipboard',
      title: '',
      body: 'permitted text',
      ...over,
    },
  })

  it('dispatches the first effect and suppresses duplicate delivery by identity', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    ws.deliverText(effect())
    ws.deliverText(effect())
    expect(received).toEqual([
      {
        sessionId: SID,
        generation: '4',
        effectId: '7',
        kind: 'clipboard',
        title: '',
        body: 'permitted text',
      },
    ])
  })

  it('dispatches a typed command snapshot and refuses malformed names', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    ws.deliverText(
      effect({ kind: 'commandSnapshot', title: '', body: '', commandNames: ['alias', 'git'] }),
    )
    ws.deliverText(effect({ kind: 'commandSnapshot', title: '', body: '', commandNames: [] }))
    ws.deliverText(
      effect({ kind: 'commandSnapshot', title: '', body: 'not empty', commandNames: ['forged'] }),
    )
    ws.deliverText(effect({ kind: 'clipboard', commandNames: ['unexpected'] }))
    expect(received).toEqual([
      {
        sessionId: SID,
        generation: '4',
        effectId: '7',
        kind: 'commandSnapshot',
        title: '',
        body: '',
        commandNames: ['alias', 'git'],
      },
    ])
  })

  it('dispatches and deduplicates an empty promptBoundary observation', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    ws.deliverText(effect({ kind: 'promptBoundary', screenRevision: 7, title: '', body: '' }))
    ws.deliverText(effect({ kind: 'promptBoundary', screenRevision: 7, title: '', body: '' }))
    expect(received).toEqual([
      {
        sessionId: SID,
        generation: '4',
        effectId: '7',
        kind: 'promptBoundary',
        title: '',
        body: '',
        screenRevision: 7,
      },
    ])
  })

  it('requires a safe screen revision only on promptBoundary', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    ws.deliverText(effect({ kind: 'promptBoundary', title: '', body: '' }))
    ws.deliverText(
      effect({
        kind: 'promptBoundary',
        screenRevision: Number.MAX_SAFE_INTEGER + 1,
        title: '',
        body: '',
      }),
    )
    ws.deliverText(effect({ kind: 'notification', screenRevision: 1 }))
    expect(received).toEqual([])
  })

  it('delivers a nonce-free recovery effect by episode id and refuses nonce fields', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    const episodeId = 'rec-' + 'ab'.repeat(16)
    ws.deliverText(effect({ kind: 'recovery', title: '', body: '', episodeId }))
    ws.deliverText(
      effect({ kind: 'recovery', title: '', body: '', episodeId, fence: 'ab'.repeat(32) }),
    )
    expect(received).toEqual([
      {
        sessionId: SID,
        generation: '4',
        effectId: '7',
        kind: 'recovery',
        title: '',
        body: '',
        episodeId,
      },
    ])
  })

  it('does not turn a full frame into a non-visual side effect', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    ws.deliverBinary(
      encodeFrame(SID, new TextEncoder().encode('{"revision":9}'), MSG_TYPE_METADATA),
    )
    expect(received).toEqual([])
  })

  it('delivers a notification once when its event is replayed', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    ws.deliverText(effect({ kind: 'notification', title: 'Tests failed', body: 'finished' }))
    ws.deliverText(effect({ kind: 'notification', title: 'Tests failed', body: 'finished' }))
    expect(received).toHaveLength(1)
    expect(received[0]).toMatchObject({
      kind: 'notification',
      title: 'Tests failed',
      body: 'finished',
    })
  })

  it('refuses unknown kinds and malformed identities', async () => {
    const { session, ws } = await connectedSession()
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    ws.deliverText(effect({ kind: 'input' }))
    ws.deliverText(effect({ effectId: '0' }))
    expect(received).toEqual([])
  })

  it('buffers an event delivered before the pane registers its handler', async () => {
    const { session, ws } = await connectedSession()
    ws.deliverText(effect({ kind: 'notification', title: 'Build complete', body: 'done' }))
    const received: SessionEffect[] = []
    session.onEffect((value) => received.push(value))
    expect(received).toHaveLength(1)
    expect(received[0]).toMatchObject({
      kind: 'notification',
      title: 'Build complete',
      body: 'done',
    })
  })
})

describe('block.outputStart notification', () => {
  it('delivers a valid screen anchor and refuses unsafe or malformed coordinates', async () => {
    const client = new WSClient(mockDispatcher())
    client.start()
    await Promise.resolve()
    const ws = socket()
    ws.serverAccepts()
    const received: unknown[] = []
    client.onBlockOutputStart((fact) => received.push(fact))
    const valid = {
      entryId: 'entry-1',
      row: 4,
      screenRevision: 12,
      bufferKind: 'alternate',
      bufferInstance: '2',
      cols: 80,
      rows: 24,
    }
    ws.deliverText({ jsonrpc: '2.0', method: 'block.outputStart', params: valid })
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'block.outputStart',
      params: { ...valid, row: Number.MAX_SAFE_INTEGER + 1 },
    })
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'block.outputStart',
      params: { ...valid, bufferInstance: '0' },
    })
    expect(received).toEqual([valid])
    client.close()
  })
})
