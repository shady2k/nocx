// A network between the app and a fixture that can be made to misbehave on cue.
//
// This is the e2e twin of the Go test proxy in `internal/sshtest`
// (faultproxy.go), and it exists as a second implementation for a reason worth
// stating rather than discovering. That one is a Go package reached from a
// `*testing.T`: it registers `t.Cleanup`, it lives inside the test binary, and
// there is no export, flag or build tag that would let a Playwright spec reach
// it — the spec is a different process in a different language. So the choice
// was to write this, or to add an exported relay plus a control protocol on
// `cmd/e2e-sshd`; a fifty-line Node server beside the specs that use it is the
// smaller thing to own.
//
// The VOCABULARY is deliberately identical — pass, blackhole, slow, cut,
// silence-established, hold-banner, reboot — so the two read as one concept in two places
// rather than as two ideas. The Go one also stages one-way loss,
// reset, refuse and bandwidth; none of those is written here yet because no
// spec needs one. A spec that does is where the same mode belongs, and its
// assertion is the spec's business: this file only has to make the wire behave
// the way the Go one makes it behave.
//
// It forwards BYTES, not packets, so it stages the application's view: a write
// that returns success and a reply that never arrives. That is what an SSH
// client sees through a black-holed flow, and it is deliberately stronger than
// a suspended laptop's socket — the kernel's own TCP keepalive cannot rescue a
// client whose peer is still answering at the TCP layer. Everything the
// product must notice, it has to notice from the SSH layer alone.
//
// WHY NOT SIGSTOP THE FIXTURE, which needs no code at all: a stopped sshd
// stops answering on every connection AND stops accepting new ones, so the
// reconnect the spec exists to watch could not succeed. The whole journey
// needs the far side alive while one flow is dead, and only a per-flow fault
// gives that.
import net from 'node:net'

/** What the network is doing right now. */
export type FaultMode = 'pass' | 'blackhole' | 'slow'

export interface FaultProxy {
  /** The loopback port to point a profile at. */
  readonly port: number
  /** Forward both directions unchanged. */
  pass(): void
  /**
   * Keep every socket open and forward nothing.
   *
   * Reads continue and the bytes are discarded, so the writer's send never
   * blocks and never fails: the connection looks perfectly healthy from the
   * outside and is entirely deaf. This is the suspended laptop.
   */
  blackhole(): void
  /** Forward everything, late. A loaded host, not a lost one. */
  slow(delayMs: number): void
  /**
   * Hold everything on every connection that is open NOW.
   *
   * The bytes are KEPT, not dropped, and `pass()` delivers them in the order
   * they arrived: a host that was busy and comes back answers the probe it was
   * still holding. A connection made AFTER this call is untouched — the fault
   * is per-connection, not wire-wide, because the far host is still there and
   * still accepts new callers.
   */
  silenceEstablished(): void
  /** Accept new connections and hold their SSH exchange until pass(). */
  holdBanner(): void
  /**
   * Stage a host that lost the flow's state without saying so.
   *
   * Whatever the silence was holding is discarded, nothing more is forwarded,
   * and the NEXT byte on a flow that is open now is answered with a reset —
   * what a host that was rebooted behind a flow does to a byte it no longer
   * has state for. New connections still pass, because the rebooted host
   * accepts them.
   */
  reboot(): void
  /**
   * How many chunks the current silence has queued and not yet delivered — the
   * e2e twin of `sshtest.FaultProxy.HeldChunks()`. Lets tests wait on the
   * observable fact that bytes reached the relay buffer before switching mode.
   */
  heldChunks(): number
  /** Total buffered bytes currently held across silenced flows. */
  heldBytes(): number
  /** Destroy every live socket. The LOUD loss, for contrast. */
  cut(): void
  /** Stop listening and drop everything. Idempotent. */
  close(): Promise<void>
}

/** One relayed connection: the two directions and the faults marked on it. */
interface Flow {
  /** The client half: what the application holds. */
  client: net.Socket
  /** The fixture half. */
  upstream: net.Socket
  /**
   * silenceEstablished's mark on THIS connection: its bytes are held while the
   * flow itself stays open, and a connection made after the call is not
   * marked. Read per chunk, like every other switch here.
   */
  silent: boolean
  /**
   * reboot marks a flow whose host has lost its state: the next byte on it is
   * answered with a reset.
   */
  reboot: boolean
  /** Bytes held in the client→fixture direction, in arrival order. */
  toUpstream: Buffer[]
  /** Bytes held in the fixture→client direction, in arrival order. */
  toClient: Buffer[]
}

/**
 * Start a relay in front of `upstream` (host, port) and return it in `pass`.
 *
 * The mode is read per chunk rather than captured per connection, so a switch
 * takes effect on flows that are already open — which is the whole point: the
 * spec changes the network under a live session.
 */
export async function startFaultProxy(
  upstreamHost: string,
  upstreamPort: number,
): Promise<FaultProxy> {
  let mode: FaultMode = 'pass'
  let delayMs = 0
  let closed = false
  let holdBanner = false
  const sockets = new Set<net.Socket>()
  const flows = new Set<Flow>()

  const track = (s: net.Socket) => {
    sockets.add(s)
    s.on('close', () => sockets.delete(s))
    // A relayed socket dying is ordinary — the peer closed, or `cut` did it.
    // Without a handler Node raises it to an unhandled 'error' and fails the
    // whole spec for something the spec asked for.
    s.on('error', () => void s.destroy())
  }

  /** One direction. Discards while black-holed; delays while slow. */
  const pump = (src: net.Socket, dst: net.Socket, flow: Flow, held: Buffer[]): void => {
    src.on('data', (chunk: Buffer) => {
      if (mode === 'blackhole') return
      // THE REBOOT WINS OVER EVERYTHING. The host holds no state for this
      // flow any more, so the byte it is offered is answered with a reset
      // rather than carried — which is what a rebooted host does, and what
      // makes the loss a transport error rather than a silence.
      if (flow.reboot) {
        flow.reboot = false
        resetFlow(flow)
        return
      }
      if (flow.silent) {
        // KEPT, not dropped: the host was busy, not gone, and `pass()`
        // delivers the backlog in the order it arrived.
        held.push(chunk)
        return
      }
      if (held.length > 0) {
        // The silence was lifted a moment ago and older bytes are still
        // queued: they go first, in order, or the reader would see the stream
        // reordered.
        held.push(chunk)
        for (const pending of held.splice(0, held.length)) {
          if (!dst.destroyed) dst.write(pending)
        }
        return
      }
      if (mode === 'slow' && delayMs > 0) {
        // LATENCY, not throttling, and the difference is the whole test.
        //
        // Pausing the source until each chunk's delay elapsed would serialize
        // them: N chunks would cost N x delayMs, so a keepalive reply queues
        // behind whatever the shell happened to be printing and blows the
        // prober's budget. That is not a slow host, it is a narrow pipe, and
        // it made "answering late" indistinguishable from "not answering at
        // all" — measured: the tab read `Connection lost` where the test
        // asserted `slow`.
        //
        // Every chunk is therefore delayed by the SAME constant and they fly
        // concurrently, which is what a long link does. Order is preserved
        // because equal timers fire in the order they were scheduled.
        setTimeout(() => {
          if (!dst.destroyed) dst.write(chunk)
        }, delayMs)
        return
      }
      if (!dst.destroyed) dst.write(chunk)
    })
    // Do NOT propagate end/close across the relay while black-holed: a flow
    // that is deaf must not also look closed, or the client learns of the loss
    // the loud way and the fault stops being the one being staged.
    src.on('close', () => {
      if (mode !== 'blackhole' && !dst.destroyed) dst.destroy()
    })
  }

  /** The flows that are open at this instant. */
  const openFlows = (): Flow[] => [...flows]

  /**
   * A host that was rebooted behind a flow answers the next byte with a
   * reset, and both ends learn it by reset rather than by an orderly end of
   * file.
   */
  const resetFlow = (flow: Flow): void => {
    for (const s of [flow.client, flow.upstream]) {
      if (s.destroyed) continue
      // `resetAndDestroy` sends a RST where `destroy` sends a FIN, and the
      // difference is the whole point: a FIN reads as an orderly end, which
      // the client takes for a closed connection rather than a dead one.
      s.resetAndDestroy()
    }
  }

  // Leave Nagle off on both legs so pass mode does not add delays to SSH writes.
  const server = net.createServer({ noDelay: true }, (client) => {
    if (closed) {
      client.destroy()
      return
    }
    track(client)
    const upstream = net.connect({ port: upstreamPort, host: upstreamHost, noDelay: true })
    track(upstream)
    const flow: Flow = {
      client,
      upstream,
      silent: holdBanner,
      reboot: false,
      toUpstream: [],
      toClient: [],
    }
    flows.add(flow)
    client.on('close', () => flows.delete(flow))
    upstream.on('close', () => flows.delete(flow))
    pump(client, upstream, flow, flow.toUpstream)
    pump(upstream, client, flow, flow.toClient)
  })

  await new Promise<void>((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })

  const address = server.address()
  if (address === null || typeof address === 'string') {
    throw new Error('fault proxy: listen did not yield a TCP address')
  }
  const port = address.port

  return {
    port,
    pass() {
      mode = 'pass'
      holdBanner = false
      delayMs = 0
      // A SILENCE ENDS HERE, and the backlog it kept is delivered in order:
      // the host was busy, not gone, and it answers what it was holding.
      for (const flow of openFlows()) {
        flow.silent = false
        for (const pending of flow.toUpstream.splice(0, flow.toUpstream.length)) {
          if (!flow.upstream.destroyed) flow.upstream.write(pending)
        }
        for (const pending of flow.toClient.splice(0, flow.toClient.length)) {
          if (!flow.client.destroyed) flow.client.write(pending)
        }
      }
    },
    blackhole() {
      mode = 'blackhole'
    },
    slow(ms: number) {
      mode = 'slow'
      delayMs = ms
    },
    silenceEstablished() {
      for (const flow of openFlows()) {
        flow.silent = true
      }
    },
    holdBanner() {
      holdBanner = true
    },
    reboot() {
      for (const flow of openFlows()) {
        flow.silent = false
        flow.toUpstream.length = 0
        flow.toClient.length = 0
        flow.reboot = true
      }
    },
    heldChunks() {
      let total = 0
      for (const flow of openFlows()) {
        total += flow.toUpstream.length + flow.toClient.length
      }
      return total
    },
    heldBytes() {
      let total = 0
      for (const flow of openFlows()) {
        for (const chunk of flow.toUpstream) total += chunk.length
        for (const chunk of flow.toClient) total += chunk.length
      }
      return total
    },
    cut() {
      for (const s of sockets) s.destroy()
    },
    async close() {
      if (closed) return
      closed = true
      const done = new Promise<void>((resolve) => {
        server.close(() => resolve())
      })
      for (const s of sockets) s.destroy()
      sockets.clear()
      flows.clear()
      server.unref()
      await done
    },
  }
}
