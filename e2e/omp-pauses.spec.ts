/**
 * NOCX_PROFILE_OMP=1 PW_PROJECTS=webkit npx playwright test e2e/omp-pauses.spec.ts
 * Requires omp on the stand's PATH (measured with 19.6.0). A local provider
 * keeps cadence independent of inference and runs without a personal profile.
 *
 * The numbers are printed to stdout, one JSON line per turn and one for the
 * run. They cannot live only in the test's output directory: preserveOutput is
 * 'failures-only' (playwright.config.ts), so a green run deletes that directory
 * together with the attached per-turn records — the command above would report
 * `1 passed` and no measurements at all. Each line names the project it
 * measured, so a run that was not pinned to webkit says so.
 */
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { once } from 'node:events'
import { join } from 'node:path'
import { clickIntoEditor, expect, promptReady, test } from './harness'
import { percentile } from './frame-budget.mts'
import { readStand } from './stand'

/** One sampled window's worth of everything the renderer was doing in it. */
interface Gap {
  at: number
  ms: number
  /** Time inside rAF callbacks: the renderer's own frame work. */
  callbacks: number
  /** Time inside handlers that ran on a binary frame (frontend/src/ipc.ts). */
  binary: number
  /** Time inside handlers that ran on a text frame (frontend/src/dispatcher.ts). */
  control: number
  /** binary + control: all WebSocket handler time. */
  socket: number
  packets: number
  messages: number
}

interface TurnRecord {
  frames: number
  gaps: Gap[]
}

test.use({ trace: 'off' })

// Skipped where it is declared, not from inside the body: a body-level skip has
// already created the `page` fixture and reset the shared stand by the time it
// decides, so every ordinary CI shard paid a stand reset and a browser page for
// a test that never ran. `--list` still collects the file, which is what
// e2e/check-coverage.mjs reads.
//
// The boolean form, not `test.skip(({ browserName }) => …)`: the fixture-taking
// form annotates only tests declared with the root `@playwright/test` object and
// does nothing at all for the harness's extended one (measured on 1.61.1 — the
// test ran with no annotation and no error). `browserName` is therefore not
// available here, so the project gate is the documented PW_PROJECTS=webkit
// rather than a second skip that would have to run inside the body.
test.skip(
  process.env.NOCX_PROFILE_OMP !== '1',
  'local OMP profile: NOCX_PROFILE_OMP=1 PW_PROJECTS=webkit npx playwright test e2e/omp-pauses.spec.ts',
)

function summarize(browser: string, record: TurnRecord) {
  const summed = (key: keyof Gap) => record.gaps.reduce((total, gap) => total + gap[key], 0)
  const intervals = record.gaps.map((gap) => gap.ms)
  return {
    browser,
    frames: record.frames,
    intervals: intervals.length,
    longestGapMs: Math.round(Math.max(0, ...intervals)),
    p95GapMs: Math.round(percentile(intervals, 0.95)),
    callbacksMs: Math.round(summed('callbacks')),
    binaryMs: Math.round(summed('binary')),
    controlMs: Math.round(summed('control')),
    socketMs: Math.round(summed('socket')),
    packets: summed('packets'),
    messages: summed('messages'),
  }
}

test('profile full-screen OMP frame gaps while answers stream', async ({ page }, info) => {
  test.setTimeout(180_000)
  const server = createServer(async (req, res) => {
    if (req.url !== '/v1/chat/completions' || req.method !== 'POST') {
      res.writeHead(404).end()
      return
    }
    let body = ''
    req.setEncoding('utf8')
    for await (const chunk of req) body += chunk
    // A turn can issue multiple requests. Use the latest prompt in the
    // conversation, not the ordinal of an HTTP request.
    const id = Array.from(body.matchAll(/profile-turn-(\d+)/g)).at(-1)?.[1]
    res.writeHead(200, { 'Content-Type': 'text/event-stream' })
    const send = (content: string, stop = false) => {
      const chunk = {
        id: `chatcmpl-${id}`,
        model: 'probe',
        object: 'chat.completion.chunk',
        created: Math.floor(Date.now() / 1000),
        choices: [
          { index: 0, delta: { role: 'assistant', content }, finish_reason: stop ? 'stop' : null },
        ],
      }
      res.write(`data: ${JSON.stringify(chunk)}\n\n`)
    }
    if (!id) {
      send('ok', true)
      res.end('data: [DONE]\n\n')
      return
    }
    let line = 0
    const timer = setInterval(() => {
      send(
        `- **ROW${id}:${++line}** processing \`src/terminal.ts\` in the local workspace. Status: ok.\n`,
      )
      if (line === 300) {
        clearInterval(timer)
        send(`FINISHED-${id}`, true)
        res.end('data: [DONE]\n\n')
      }
    }, 40)
    res.once('close', () => clearInterval(timer))
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  try {
    const address = server.address()
    if (!address || typeof address === 'string') throw new Error('missing local provider port')
    const home = mkdtempSync(join(readStand().home, 'profile-'))
    const agent = join(home, '.omp', 'agent')
    mkdirSync(agent, { recursive: true })
    mkdirSync(join(home, 'work'))
    writeFileSync(join(agent, 'config.yml'), 'tui:\n  screen: fullscreen\n')
    writeFileSync(
      join(agent, 'models.yml'),
      JSON.stringify({
        providers: {
          localbench: {
            baseUrl: `http://127.0.0.1:${address.port}/v1`,
            api: 'openai-completions',
            apiKey: 'local',
            models: [{ id: 'probe', name: 'Probe', contextWindow: 200000, maxTokens: 32000 }],
          },
        },
      }),
    )
    writeFileSync(
      join(home, 'start.sh'),
      `set -eu
cd "$(dirname "$0")"
export HOME="$PWD"
cd work
exec env -i HOME="$HOME" PATH="$PATH" TERM=xterm-256color LANG=C.UTF-8 omp --no-tools --offline --no-title --no-session --model localbench/probe profile-turn-1
`,
    )
    await page.addInitScript(() => {
      const raf = window.requestAnimationFrame.bind(window)
      let last = performance.now(),
        callbacks = 0,
        binary = 0,
        control = 0,
        packets = 0,
        messages = 0,
        frames = 0
      const gaps: {
        at: number
        ms: number
        callbacks: number
        binary: number
        control: number
        socket: number
        packets: number
        messages: number
      }[] = []
      window.requestAnimationFrame = (fn) =>
        raf((t) => {
          const start = performance.now()
          try {
            fn(t)
          } finally {
            callbacks += performance.now() - start
          }
        })
      // The split names the FRAME, not the way the handler was attached: it
      // stays right if a plane moves from one subscription form to the other.
      //
      // ONE FRAME, ONE COUNT. Both planes hear the same `MessageEvent` on the
      // same socket — the frame plane through `onmessage`, the JSON-RPC plane
      // through its 'message' listener — so counting inside each wrapper
      // counted every frame twice, while the TIME is genuinely the sum of both
      // handlers' work and stays added per invocation. The event object is what
      // identifies a frame; the WeakSet holds it only while something else does.
      const counted = new WeakSet<MessageEvent>()
      const timed = (event: MessageEvent, run: () => void) => {
        const start = performance.now()
        const binaryFrame = event.data instanceof ArrayBuffer
        try {
          run()
        } finally {
          const elapsed = performance.now() - start
          if (binaryFrame) binary += elapsed
          else control += elapsed
          if (!counted.has(event)) {
            counted.add(event)
            if (binaryFrame) packets++
            else messages++
          }
        }
      }
      // BOTH WAYS THE PRODUCT LISTENS ON ONE SOCKET ARE MEASURED. The frame
      // plane assigns `onmessage` (frontend/src/ipc.ts) and the JSON-RPC plane
      // adds a 'message' listener (frontend/src/dispatcher.ts) — counting only
      // the first put a whole synchronous control handler (session effects,
      // block.grew, heartbeat) into "unexplained" time while this spec claimed
      // to measure WebSocket handler time.
      const descriptor = Object.getOwnPropertyDescriptor(WebSocket.prototype, 'onmessage')!
      Object.defineProperty(WebSocket.prototype, 'onmessage', {
        ...descriptor,
        set(fn: WebSocket['onmessage']) {
          descriptor.set!.call(
            this,
            fn &&
              function (this: WebSocket, event: MessageEvent) {
                timed(event, () => fn.call(this, event))
              },
          )
        },
      })
      // addEventListener lives on EventTarget, so the patch is there and passes
      // everything that is not a WebSocket message straight through.
      const added = new WeakMap<
        EventTarget,
        Map<EventListenerOrEventListenerObject, EventListener>
      >()
      const addDescriptor = Object.getOwnPropertyDescriptor(
        EventTarget.prototype,
        'addEventListener',
      )!
      const removeDescriptor = Object.getOwnPropertyDescriptor(
        EventTarget.prototype,
        'removeEventListener',
      )!
      const add = addDescriptor.value as EventTarget['addEventListener']
      const remove = removeDescriptor.value as EventTarget['removeEventListener']
      Object.defineProperty(EventTarget.prototype, 'addEventListener', {
        ...addDescriptor,
        value(
          this: EventTarget,
          type: string,
          listener: EventListenerOrEventListenerObject | null,
          options?: boolean | AddEventListenerOptions,
        ) {
          if (!(this instanceof WebSocket) || type !== 'message' || !listener) {
            return add.call(this, type, listener, options)
          }
          let wrappers = added.get(this)
          if (!wrappers) added.set(this, (wrappers = new Map()))
          let wrapper = wrappers.get(listener)
          if (!wrapper) {
            const target = listener
            wrapper = function (this: WebSocket, event: Event) {
              timed(event as MessageEvent, () =>
                typeof target === 'function' ? target.call(this, event) : target.handleEvent(event),
              )
            }
            wrappers.set(listener, wrapper)
          }
          return add.call(this, type, wrapper, options)
        },
      })
      // The product detaches with the handler it passed (frontend/src/
      // dispatcher.ts 655,666), so the pair is what keeps that unsubscribe —
      // and with it the reconnect path — working.
      Object.defineProperty(EventTarget.prototype, 'removeEventListener', {
        ...removeDescriptor,
        value(
          this: EventTarget,
          type: string,
          listener: EventListenerOrEventListenerObject | null,
          options?: boolean | EventListenerOptions,
        ) {
          const wrappers = added.get(this)
          const wrapper = wrappers?.get(listener!) ?? null
          if (!(this instanceof WebSocket) || type !== 'message' || !wrapper) {
            return remove.call(this, type, listener, options)
          }
          wrappers!.delete(listener!)
          return remove.call(this, type, wrapper, options)
        },
      })
      const sample = () => {
        const now = performance.now()
        if (now - last > 50)
          gaps.push({
            at: last,
            ms: now - last,
            callbacks,
            binary,
            control,
            socket: binary + control,
            packets,
            messages,
          })
        last = now
        callbacks = binary = control = packets = messages = 0
        frames++
        raf(sample)
      }
      raf(sample)
      Object.assign(window, {
        takeGaps: () => {
          const result = { frames, gaps: gaps.splice(0) }
          frames = 0
          return result
        },
      })
    })
    await page.goto('/')
    await promptReady(page)
    await clickIntoEditor(page)
    await page.keyboard.type(`sh ~/${home.split('/').pop()}/start.sh`)
    await page.keyboard.press('Enter')
    const grid = page.locator('.pane.active .inner-fullscreen .terminal-live-grid')
    await expect(grid).toContainText(/exit setup|ROW1:/, { timeout: 30000 })
    if ((await grid.textContent())?.includes('exit setup')) await page.keyboard.press('Control+c')
    const take = () =>
      page.evaluate(() =>
        (window as Window & typeof globalThis & { takeGaps(): TurnRecord }).takeGaps(),
      )
    const records: TurnRecord[] = []
    for (let i = 1; i <= 5; i++) {
      if (i > 1) {
        await page.keyboard.type(`profile-turn-${i}`)
        await page.keyboard.press('Enter')
      }
      await expect(grid).toContainText(`ROW${i}:`, { timeout: 20000 })
      await take()
      await expect(grid).toContainText(`FINISHED-${i}`, { timeout: 30000 })
      const record: TurnRecord = await take()
      records.push(record)
      // Turn by turn, so a run that dies at turn 4 still leaves turns 1–3 in the
      // log — and a green run leaves all five, which an attached file cannot.
      console.log(
        'omp-pauses-turn',
        JSON.stringify({ turn: i, ...summarize(info.project.name, record) }),
      )
      // Each record covers one interval, not unrelated maxima from a whole
      // run. Unaccounted wall time is not necessarily GC or layout.
      const path = info.outputPath(`omp-turn-${i}.json`)
      writeFileSync(path, JSON.stringify(record))
      await info.attach(`omp-turn-${i}`, { path, contentType: 'application/json' })
    }
    console.log(
      'omp-pauses-run',
      JSON.stringify(
        summarize(info.project.name, {
          frames: records.reduce((total, record) => total + record.frames, 0),
          gaps: records.flatMap((record) => record.gaps),
        }),
      ),
    )
  } finally {
    server.close()
    server.closeAllConnections()
  }
})
