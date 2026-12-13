/**
 * NOCX_SOAK_MINUTES=180 PW_PROJECTS=webkit npx playwright test e2e/webkit-soak.spec.ts
 * Use 1 for a smoke run. Two real PTYs, no account or network provider.
 * The hidden TUI keeps streaming; the foreground one exits and reopens
 * between samples so the terminal accumulates completed commands too.
 */
import { appendFileSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { percentile } from './frame-budget.mts'
import { clickIntoEditor, expect, promptReady, test } from './harness'
import { readStand } from './stand'

const producer = String.raw`
const {stdin,stdout}=process
stdin.setRawMode(true)
stdout.write('\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h')
let tick=0, position=10000, pending=''
function paint(){
  let text='\x1b[?2026h\x1b[H'+process.argv[2]+' tick='+ ++tick+' position='+position+' \x1b[K'
  for(let i=1;i<stdout.rows-1;i++){
    text+='\r\n\x1b[36mROW'+(i+position)+'\x1b[0m processing \x1b[32msrc/terminal.ts\x1b[0m status: ok\x1b[K'
  }
  stdout.write(text+'\x1b[?2026l')
}
const timer=setInterval(paint,100)
stdin.on('data',chunk=>{
  if(chunk.includes(3)){
    clearInterval(timer)
    stdin.setRawMode(false)
    stdin.pause()
    stdout.write('\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[?1049lcompleted soak window\r\n')
    return
  }
  pending+=chunk
  for(const match of pending.matchAll(/\x1b\[<(64|65);\d+;\d+M/g)){
    position+=match[1]==='64'?-1:1
  }
  pending=pending.slice(pending.lastIndexOf('M')+1).slice(-64)
  paint()
})
`

/** Limit RSS to this worker's WebKit descendants. Null for a remote browser
 * or a host without procfs; never silently count another user's WebKit. */
function webProcessKiB(): number | null {
  if (process.platform !== 'linux') return null
  const parents = new Map<number, number>()
  const sizes = new Map<number, number>()
  for (const entry of readdirSync('/proc')) {
    if (!/^\d+$/.test(entry)) continue
    try {
      const status = readFileSync(`/proc/${entry}/status`, 'utf8')
      parents.set(+entry, Number(status.match(/^PPid:\s+(\d+)/m)?.[1]))
      const size = status.match(/^VmRSS:\s+(\d+)/m)?.[1]
      if (size && /^Name:\s+(WPEWebProcess|WebKitWebProces)/m.test(status)) sizes.set(+entry, +size)
    } catch {
      /* A process can exit during enumeration. */
    }
  }
  let total = 0
  for (const [pid, size] of sizes) {
    let parent = parents.get(pid)
    while (parent && parent !== process.pid) parent = parents.get(parent)
    if (parent === process.pid) total += size
  }
  return total || null
}

test.use({ trace: 'off' })
test('profile WebKit scrolling with a busy background PTY and growing history', async ({
  page,
  browserName,
}, info) => {
  test.skip(browserName !== 'webkit' || !process.env.NOCX_SOAK_MINUTES, 'opt-in WebKit soak')
  const minutes = Number(process.env.NOCX_SOAK_MINUTES)
  if (!Number.isSafeInteger(minutes) || minutes < 1 || minutes > 1440)
    throw new Error('Specify 1–1440 minutes')
  const duration = minutes * 60_000
  test.setTimeout(duration + 120_000)
  const file = info.outputPath('webkit-soak.jsonl')
  writeFileSync(join(readStand().home, 'soak.mjs'), producer)
  await page.goto('/')
  const grid = page.locator('.pane.active .inner-fullscreen .terminal-live-grid')
  async function start(label: string) {
    await promptReady(page)
    await clickIntoEditor(page)
    await page.keyboard.type(`node ~/soak.mjs ${label}`)
    await page.keyboard.press('Enter')
    await expect(grid).toContainText(`${label} tick=`, { timeout: 15000 })
  }
  await start('background')
  await page.locator('[aria-label="New tab"]').click()
  const began = Date.now()
  let windowIndex = 0
  do {
    const label = `foreground-${++windowIndex}`
    await start(label)
    const sample = await grid.evaluate(async (el) => {
      const gaps: number[] = []
      const box = el.getBoundingClientRect()
      let events = 0,
        moves = 0,
        previous = '',
        last = performance.now()
      const start = last
      // One fixed measurement window, never an array that grows with uptime.
      while (performance.now() - start < 20_000) {
        await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
        const now = performance.now()
        gaps.push(now - last)
        last = now
        const position = el.textContent?.match(/position=(\d+)/)?.[1]
        if (position && position !== previous) {
          if (previous) moves++
          previous = position
        }
        el.dispatchEvent(
          new WheelEvent('wheel', {
            bubbles: true,
            cancelable: true,
            deltaMode: 1,
            deltaY: Math.floor((now - start) / 1000) % 2 ? 1 : -1,
            clientX: box.left + box.width / 2,
            clientY: box.top + box.height / 2,
          }),
        )
        events++
      }
      return { gaps, events, moves, nodes: document.getElementsByTagName('*').length }
    })
    const { gaps, ...counts } = sample
    await page.keyboard.press('Control+c')
    await promptReady(page)
    const blocks = page.locator('.pane.active .cmd-block')
    await expect(blocks.last()).toContainText('completed soak window')
    const record = {
      windowIndex,
      elapsedMs: Date.now() - began,
      ...counts,
      blocks: await blocks.count(),
      p50: percentile(gaps, 0.5),
      p95: percentile(gaps, 0.95),
      p99: percentile(gaps, 0.99),
      longest: Math.max(...gaps),
      over50: gaps.filter((ms) => ms > 50).length,
      webProcessKiB: webProcessKiB(),
    }
    appendFileSync(file, JSON.stringify(record) + '\n')
    expect(counts.moves).toBeGreaterThan(0)
  } while (Date.now() - began < duration)
  await page.locator('.nocx-tab').first().click()
  await expect(grid).toContainText('background tick=')
  const tick = await grid.textContent()
  await expect.poll(() => grid.textContent()).not.toBe(tick)
  await page.keyboard.press('Control+c')
  await promptReady(page)
  await info.attach('webkit-soak', { path: file, contentType: 'application/x-ndjson' })
})
