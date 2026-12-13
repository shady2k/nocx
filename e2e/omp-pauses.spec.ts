/**
 * NOCX_PROFILE_OMP=1 PW_PROJECTS=webkit npx playwright test e2e/omp-pauses.spec.ts
 * Requires omp on the stand's PATH (measured with 19.6.0). A local provider
 * keeps cadence independent of inference and runs without a personal profile.
 */
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { once } from 'node:events'
import { join } from 'node:path'
import { clickIntoEditor, expect, promptReady, test } from './harness'
import { readStand } from './stand'

test.use({ trace: 'off' })

test('profile full-screen OMP frame gaps while answers stream', async ({
  page,
  browserName,
}, info) => {
  test.skip(browserName !== 'webkit' || process.env.NOCX_PROFILE_OMP !== '1', 'local OMP profile')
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
        socket = 0,
        packets = 0,
        frames = 0
      const gaps: { at: number; ms: number; callbacks: number; socket: number; packets: number }[] =
        []
      window.requestAnimationFrame = (fn) =>
        raf((t) => {
          const start = performance.now()
          try {
            fn(t)
          } finally {
            callbacks += performance.now() - start
          }
        })
      const descriptor = Object.getOwnPropertyDescriptor(WebSocket.prototype, 'onmessage')!
      Object.defineProperty(WebSocket.prototype, 'onmessage', {
        ...descriptor,
        set(fn: WebSocket['onmessage']) {
          descriptor.set!.call(
            this,
            fn &&
              function (this: WebSocket, event: MessageEvent) {
                const start = performance.now()
                try {
                  fn.call(this, event)
                } finally {
                  socket += performance.now() - start
                  if (event.data instanceof ArrayBuffer) packets++
                }
              },
          )
        },
      })
      const sample = () => {
        const now = performance.now()
        if (now - last > 50) gaps.push({ at: last, ms: now - last, callbacks, socket, packets })
        last = now
        callbacks = socket = packets = 0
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
        (window as Window & typeof globalThis & { takeGaps(): unknown }).takeGaps(),
      )
    for (let i = 1; i <= 5; i++) {
      if (i > 1) {
        await page.keyboard.type(`profile-turn-${i}`)
        await page.keyboard.press('Enter')
      }
      await expect(grid).toContainText(`ROW${i}:`, { timeout: 20000 })
      await take()
      await expect(grid).toContainText(`FINISHED-${i}`, { timeout: 30000 })
      // Each record covers one interval, not unrelated maxima from a whole
      // run. Unaccounted wall time is not necessarily GC or layout.
      const path = info.outputPath(`omp-turn-${i}.json`)
      writeFileSync(path, JSON.stringify(await take()))
      await info.attach(`omp-turn-${i}`, { path, contentType: 'application/json' })
    }
  } finally {
    server.close()
    server.closeAllConnections()
  }
})
