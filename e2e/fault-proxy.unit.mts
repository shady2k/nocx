import { test } from 'node:test'
import assert from 'node:assert/strict'
import net from 'node:net'
import { readFileSync } from 'node:fs'
import { stripTypeScriptTypes } from 'node:module'

// Fault switches used by the SSH foundation browser journeys.
//
// `silenceEstablished` and `reboot` are the e2e twins of the Go proxy's
// switches of the same names (internal/sshtest/faultproxy.go), and they exist
// for one journey: a host that stops answering and then comes back, possibly
// rebooted behind the flow. The e2e spec needs the wire to behave the way the
// Go one makes it behave, and this file is where that behaviour is pinned —
// the spec itself asserts about panes, not about sockets.
//
// The module is loaded the way the other e2e unit tests load one: the helper
// is .ts in a CommonJS package, so Node's native runner does not load its ESM
// exports directly. Strip only types, not behaviour, and load the same helper
// as an ES module.
//
// No timing: every wait here is on an event the relay raises.

const source = readFileSync(new URL('./fault-proxy.ts', import.meta.url), 'utf8')
const { startFaultProxy } = await import(
  `data:text/javascript,${encodeURIComponent(stripTypeScriptTypes(source))}`
)

interface Echo {
  port: number
  /** Everything the fixture received, in order. */
  received: () => string
  close: () => Promise<void>
}

async function startEcho(): Promise<Echo> {
  const chunks: string[] = []
  const server = net.createServer((socket) => {
    socket.on('data', (chunk: Buffer) => {
      chunks.push(chunk.toString('utf8'))
      socket.write(chunk)
    })
    socket.on('error', () => void socket.destroy())
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const address = server.address()
  if (address === null || typeof address === 'string') {
    throw new Error('echo: listen did not yield a TCP address')
  }
  return {
    port: address.port,
    received: () => chunks.join(''),
    close: () =>
      new Promise<void>((resolve) => {
        server.close(() => resolve())
      }),
  }
}

/** One client connected through the relay, with its own reader. */
interface Client {
  socket: net.Socket
  /** Everything the client received, in order. */
  received: () => string
  /** Resolves when the socket is closed, whatever closed it. */
  closed: () => Promise<void>
  /** The error the socket died with, when it died with one. */
  failure: () => Error | undefined
}

async function connect(port: number): Promise<Client> {
  const chunks: string[] = []
  const socket = net.connect(port, '127.0.0.1')
  socket.on('data', (chunk: Buffer) => chunks.push(chunk.toString('utf8')))
  socket.on('error', () => void socket.destroy())
  await new Promise<void>((resolve, reject) => {
    socket.once('connect', resolve)
    socket.once('error', reject)
  })
  let failure: Error | undefined
  socket.on('error', (err) => {
    failure = err
  })
  const closed = new Promise<void>((resolve) => {
    socket.once('close', () => resolve())
  })
  return {
    socket,
    received: () => chunks.join(''),
    closed: () => closed,
    failure: () => failure,
  }
}

const TEST_WAIT_MS = 5_000

/**
 * Resolves once `read` satisfies `want`, and rejects when the client dies
 * first or the deadline elapses. The poll is on the OBSERVABLE, never on a
 * duration: the question is "has the byte arrived", not "has a second passed".
 */
function waitFor(
  read: () => string,
  want: string,
  closed: Promise<void>,
  timeoutMs = TEST_WAIT_MS,
): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    let settled = false
    const finish = (ok: boolean, why: string): void => {
      if (settled) return
      settled = true
      clearInterval(timer)
      clearTimeout(deadline)
      if (ok) resolve()
      else reject(new Error(why))
    }
    const timer = setInterval(() => {
      if (read().includes(want)) finish(true, '')
    }, 5)
    const deadline = setTimeout(() => {
      finish(false, `timed out after ${timeoutMs}ms waiting for ${JSON.stringify(want)}`)
    }, timeoutMs)
    void closed.then(() => finish(false, `the client died before ${want} arrived`))
  })
}

/** Polls an observable predicate until true or the bounded test deadline hits. */
function waitUntil(check: () => boolean, label: string, timeoutMs = TEST_WAIT_MS): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    if (check()) {
      resolve()
      return
    }
    let settled = false
    const finish = (ok: boolean, why: string): void => {
      if (settled) return
      settled = true
      clearInterval(timer)
      clearTimeout(deadline)
      if (ok) resolve()
      else reject(new Error(why))
    }
    const timer = setInterval(() => {
      if (check()) finish(true, '')
    }, 5)
    const deadline = setTimeout(() => {
      finish(false, `timed out after ${timeoutMs}ms waiting for ${label}`)
    }, timeoutMs)
  })
}

/** Bounds a promise (such as socket close) with a crisp failure instead of a hang. */
function withTimeout<T>(promise: Promise<T>, label: string, timeoutMs = TEST_WAIT_MS): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const deadline = setTimeout(() => {
      reject(new Error(`timed out after ${timeoutMs}ms waiting for ${label}`))
    }, timeoutMs)
    promise.then(
      (value) => {
        clearTimeout(deadline)
        resolve(value)
      },
      (err) => {
        clearTimeout(deadline)
        reject(err)
      },
    )
  })
}

test('a held banner releases the same socket and leaves later connections open', async () => {
  const echo = await startEcho()
  const proxy = await startFaultProxy('127.0.0.1', echo.port)
  try {
    proxy.holdBanner()
    const held = await connect(proxy.port)
    held.socket.write('identification\n')
    await waitUntil(
      () => proxy.heldBytes() === Buffer.byteLength('identification\n'),
      'held exchange',
    )
    assert.equal(echo.received(), '')
    assert.equal(held.received(), '')

    proxy.pass()
    await waitFor(held.received, 'identification\n', held.closed())
    assert.equal(proxy.heldChunks(), 0)

    const later = await connect(proxy.port)
    later.socket.write('later\n')
    await waitFor(later.received, 'later\n', later.closed())
  } finally {
    await proxy.close()
    await echo.close()
  }
})

test('a silenced flow holds its bytes and delivers them in order when the host speaks again', async () => {
  const echo = await startEcho()
  const proxy = await startFaultProxy('127.0.0.1', echo.port)
  try {
    const client = await connect(proxy.port)
    client.socket.write('one\n')
    await waitFor(() => client.received(), 'one', client.closed())

    proxy.silenceEstablished()
    client.socket.write('two\n')
    client.socket.write('three\n')

    // WAIT FOR THE RELAY TO ACTUALLY BUFFER BOTH WRITES before checking that
    // the echo server still saw only `one\n` and lifting the silence: without
    // this, an empty silenceEstablished() would pass on the same event-loop turn.
    const wantHeld = Buffer.byteLength('two\nthree\n')
    await waitUntil(() => proxy.heldBytes() >= wantHeld, 'silenced bytes buffered by relay')
    assert.ok(proxy.heldChunks() >= 1, 'expected at least one held chunk in relay buffer')

    // NOTHING ARRIVES while the host is silent — and the flow is not dead: the
    // socket is still open, which is the whole shape of a busy host.
    assert.equal(client.socket.destroyed, false)
    assert.equal(echo.received(), 'one\n')

    proxy.pass()
    await waitFor(() => client.received(), 'three', client.closed())
    // The backlog is delivered WHOLE and IN ORDER: the host was busy, not gone.
    assert.equal(echo.received(), 'one\ntwo\nthree\n')
    assert.equal(client.received(), 'one\ntwo\nthree\n')
    assert.equal(proxy.heldChunks(), 0)
  } finally {
    await proxy.close()
    await echo.close()
  }
})

test('a connection made after the silence is not silenced', async () => {
  const echo = await startEcho()
  const proxy = await startFaultProxy('127.0.0.1', echo.port)
  try {
    const first = await connect(proxy.port)
    proxy.silenceEstablished()

    // The far host is still there and still accepts new callers: only the
    // ESTABLISHED flow is silent.
    const second = await connect(proxy.port)
    second.socket.write('fresh\n')
    await waitFor(() => second.received(), 'fresh', second.closed())
    assert.equal(echo.received(), 'fresh\n')
    assert.equal(first.socket.destroyed, false)
  } finally {
    await proxy.close()
    await echo.close()
  }
})

test('a reboot discards the held bytes and answers the next one with a reset', async () => {
  const echo = await startEcho()
  const proxy = await startFaultProxy('127.0.0.1', echo.port)
  try {
    const client = await connect(proxy.port)
    client.socket.write('before\n')
    await waitFor(() => client.received(), 'before', client.closed())

    proxy.silenceEstablished()
    client.socket.write('held\n')
    await waitUntil(
      () => proxy.heldBytes() >= Buffer.byteLength('held\n'),
      'held bytes buffered before reboot',
    )
    proxy.reboot()
    assert.equal(proxy.heldChunks(), 0, 'reboot must discard held chunks')

    // The host lost the flow's state, so the byte it was holding is gone and
    // the NEXT byte is answered with a reset: the client learns of the death
    // as a transport error rather than as an orderly end of file.
    client.socket.write('after\n')
    await withTimeout(client.closed(), 'client reset after reboot')
    assert.equal(echo.received(), 'before\n')
    const failure = client.failure()
    assert.ok(failure, 'the client saw an orderly close, not a reset')
    assert.match(String(failure), /ECONNRESET/)
  } finally {
    await proxy.close()
    await echo.close()
  }
})

test('a connection made after the reboot still passes', async () => {
  const echo = await startEcho()
  const proxy = await startFaultProxy('127.0.0.1', echo.port)
  try {
    const first = await connect(proxy.port)
    proxy.reboot()
    first.socket.write('doomed\n')
    await withTimeout(first.closed(), 'doomed flow reset after reboot')

    // The rebooted host ACCEPTS new connections: that is what makes the
    // reconnection possible at all.
    const second = await connect(proxy.port)
    second.socket.write('after-reboot\n')
    await waitFor(() => second.received(), 'after-reboot', second.closed())
    assert.equal(echo.received(), 'after-reboot\n')
  } finally {
    await proxy.close()
    await echo.close()
  }
})
