/**
 * e2e: the "neither running nor finished" notice is a band of the pane
 * (nocx-xn63t.6.36).
 *
 * THE OWNER'S CRITERION, and this is it watched on the real product: on a
 * restored tab holding an unreconciled block, the notice's left and right
 * edges equal the pane's, and its bottom edge meets the top of what the pane
 * draws under it with a 0 px gap. Before this change the notice was a rounded
 * inset card: 8 px of the surface's own margin above it, and 32 px of the
 * kit's `margin-bottom` (`--space-8`) below it, which is the empty band the
 * owner photographed.
 *
 * # Which element is "the pane header"
 *
 * `.ui-pane-context` is the pane's own header strip, and the tree draws it
 * ONLY while an alt-screen program owns the pane — `TerminalContent`'s
 * `_syncPaneContext` sets `hidden` from `scrollback.mode !== 'fullscreen'`,
 * and e2e/visual-board.spec.ts asserts `toBeHidden()` for the ordinary
 * integrated pane. The state this spec has to produce — restored rows that
 * nobody could be asked about — has no live session at all, so no program
 * owns the pane and no header is drawn. What is drawn under the notice is the
 * pane's content. The rule is the same rule in both states, so the assertion
 * names the element that is actually under the notice and requires the gap to
 * be zero against it; when a header is drawn it is that element by
 * construction (the notice is inserted at the pane's first child, and the
 * strip is the next thing after it).
 *
 * # Why the session cannot be judged
 *
 * A coordinator replacement carries over every recorded session and judges
 * none of them at `Open` (nocx-k6p18.5). Stop the coordinator while the
 * command is still open, then end its helper before starting the replacement.
 * The replacement has nobody to ask, so the verdict is `unknown` — the third
 * state the notice exists for. The fixture waits for the OS to report that
 * the helper has exited.
 */
import { expect, type BrowserContext, type Page } from '@playwright/test'
import { execFileSync } from 'node:child_process'
import { mkdtempSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { watchPageForTest } from './failure-context'
import {
  standalone as base,
  VaultBackend,
  bindResolvableEndpoint,
  enablePets,
  promptReady,
  type BackendEndpoint,
  type DisposableRoot,
} from './harness'
import { readStand } from './stand'
import { traceparentForTest } from './trace-context.mts'

/** Lazily: the stand is started by globalSetup, which runs after Playwright
 *  has collected this file. */
const serverBin = () => readStand().server

const TAB = '.nocx-tab'
const PANE = '.pane.active'
const INPUT = `${PANE} .nocx-editor-input`
const NOTICE = `${PANE} .nocx-unreconciled-notice`

const test = base

/** The program the pane runs, and it stays in the foreground: the entry it
 *  opens is what the next coordinator carries over. */
const STAYS_OPEN = 'sleep 600'

/** Sub-pixel tolerance. Layout is fractional — a device pixel ratio and
 *  three percentage columns put edges on halves — and "flush" is a claim
 *  about the edge the person sees, not about float equality. */
const FLUSH_PX = 0.5

/** The pids of this machine's helper daemons started under one home. */
function daemonsFor(isolatedHome: string): number[] {
  try {
    return execFileSync('pgrep', ['-f', join(isolatedHome, '.nocx', 'helper')], {
      encoding: 'utf8',
    })
      .split('\n')
      .map((line) => Number(line.trim()))
      .filter((pid) => Number.isInteger(pid) && pid > 0)
  } catch {
    // pgrep exits non-zero when nothing matches, which is an answer.
    return []
  }
}

/** Whether every helper daemon under a home has gone, bounded by a deadline. */
async function daemonsGone(isolatedHome: string, withinMs: number): Promise<boolean> {
  const deadline = Date.now() + withinMs
  for (;;) {
    if (daemonsFor(isolatedHome).length === 0) return true
    if (Date.now() > deadline) return false
    const { promise, resolve: resume } = Promise.withResolvers<void>()
    setTimeout(resume, 50)
    await promise
  }
}

/**
 * End the helper daemons under one home. SIGTERM first and SIGKILL only for
 * what ignored it, each phase waited for on the OS's own answer.
 *
 * THIS IS THE FIXTURE'S OWN STEP AND NOT A PRODUCT GESTURE: what a person
 * does instead is lose the network, lock the vault or walk away from a host.
 * All of them land on the same verdict — nobody could be asked — and the
 * helper is the one this stand can end deterministically.
 */
async function endDaemonsUnder(isolatedHome: string): Promise<void> {
  if (isolatedHome === '') return
  for (const signal of ['SIGTERM', 'SIGKILL'] as const) {
    const survivors = daemonsFor(isolatedHome)
    if (survivors.length === 0) return
    for (const pid of survivors) {
      try {
        process.kill(pid, signal)
      } catch {
        /* already gone */
      }
    }
    if (await daemonsGone(isolatedHome, 15_000)) return
  }
  throw new Error(
    `this spec's helper daemon(s) ${daemonsFor(isolatedHome).join(', ')} outlived SIGTERM and SIGKILL`,
  )
}

interface Rect {
  left: number
  right: number
  top: number
  bottom: number
  width: number
  height: number
}

interface Geometry {
  pane: Rect
  host: Rect
  card: Rect
  /** The first rendered child of the pane after the notice — the pane header
   *  where the pane draws one, the pane's content otherwise. */
  under: { cls: string; rect: Rect } | null
  cardStyle: { borderRadius: string; marginBottom: string; background: string }
  paneChildren: Array<{ cls: string; hidden: boolean | 'until-found'; height: number; top: number }>
}

/** Everything this spec asserts, measured in the page, in one round trip. */
async function noticeGeometry(page: Page): Promise<Geometry> {
  return page.evaluate(
    (sel) => {
      const rect = (el: Element): Rect => {
        const r = el.getBoundingClientRect()
        return {
          left: r.left,
          right: r.right,
          top: r.top,
          bottom: r.bottom,
          width: r.width,
          height: r.height,
        }
      }
      const pane = document.querySelector(sel.pane) as HTMLElement
      const host = pane.querySelector('.nocx-unreconciled-notice') as HTMLElement
      const card = host.querySelector('.ui-status-card') as HTMLElement
      let next: Element | null = host.nextElementSibling
      while (next !== null && next.getBoundingClientRect().height === 0) {
        next = next.nextElementSibling
      }
      const style = getComputedStyle(card)
      return {
        pane: rect(pane),
        host: rect(host),
        card: rect(card),
        under: next === null ? null : { cls: (next as HTMLElement).className, rect: rect(next) },
        cardStyle: {
          borderRadius: style.borderTopLeftRadius,
          marginBottom: style.marginBottom,
          background: style.backgroundColor,
        },
        paneChildren: Array.from(pane.children).map((el) => ({
          cls: (el as HTMLElement).className,
          hidden: (el as HTMLElement).hidden,
          height: Math.round(el.getBoundingClientRect().height),
          top: Math.round(el.getBoundingClientRect().top),
        })),
      }
    },
    { pane: PANE },
  )
}

test.describe('the third state sits in the pane as a band (nocx-xn63t.6.36)', () => {
  let backend: VaultBackend
  let context: BrowserContext | undefined
  let page: Page
  let endpoint: BackendEndpoint

  test.beforeAll(async ({ browser }, testInfo) => {
    // THE HOOK'S OWN CEILING, BECAUSE ITS WAITS ALREADY EXCEED THE SUITE'S. The
    // waits below sum to 60 s (10 s for the overlay, 10 s for the prompt, 10 s
    // for its focus, 30 s for the tab) and `backend.start()` runs before them,
    // so a 30 s ceiling makes the last wait unreachable by construction — a
    // slow machine fails the hook where the same machine would have passed the
    // test. Measured in the container on 2 vCPU, where the second run closed
    // the overlay and was cut off inside `promptReady`; CI's 4-vCPU runner
    // reaches the end of the hook, which is why only the test body was ever
    // seen failing there.
    testInfo.setTimeout(120_000)
    const home: DisposableRoot = { root: mkdtempSync(join(tmpdir(), 'nocx-notice-band-')) }
    backend = new VaultBackend(serverBin(), home)
    endpoint = await backend.start()
    await enablePets(endpoint)
    context = await browser.newContext({
      baseURL: readStand().baseURL,
      viewport: { width: 1280, height: 800 },
    })
    page = await context.newPage()
    watchPageForTest(testInfo.testId, page, 'page', { closeAfterReport: false })
    const traceparent = traceparentForTest(testInfo.testId)
    await bindResolvableEndpoint(page, async () => ({
      ok: true,
      host: '127.0.0.1',
      ...endpoint,
      kind: '',
      message: '',
      remedy: '',
      traceparent,
    }))
    // Load the initial pane as fixture setup. The test starts with its
    // shell ready so it measures recovery after the coordinator is lost.
    await page.goto('/')
    await promptReady(page)
    await expect(page.locator(TAB)).toHaveCount(1, { timeout: 30_000 })
  })

  test.afterAll(async () => {
    await context?.close()
    backend?.stop()
    let isolatedHome = ''
    try {
      isolatedHome = backend.isolatedHome
    } catch {
      /* the backend never started, so it started no daemon either */
    }
    await endDaemonsUnder(isolatedHome)
  })

  test('the notice spans the pane and meets what is under it with no gap', async () => {
    // THE CEILING HAS TO BE ABOVE THE WAITS THIS TEST DECLARES (30 s for the
    // running block, 90 s for the restored tab, 30 s for the connection overlay
    // to close, 60 s for the notice, and the crash, the restart and the reload
    // between them). The suite's 30 s ceiling
    // exists to cut off a test that hangs; this one spends that much on its
    // FIRST wait and then asks for 150 s more, so at 30 s Playwright cut it off
    // while it was still legitimately waiting. Measured in CI run 49147555686,
    // `ci-e2e (webkit, 1)`: the failure was this arithmetic, not a missing
    // notice — the declared waits below are unchanged, so a notice that does
    // not arrive still fails the test they are set for.
    test.setTimeout(240_000)
    const input = page.locator(INPUT)
    await input.fill(STAYS_OPEN)
    await page.keyboard.press('Enter')
    await expect(page.locator(`${PANE} .cmd-block.cmd-block-running`)).toBeVisible({
      timeout: 30_000,
    })

    // Stop the coordinator before the helper can report that the command
    // ended. The replacement starts with an open record and no helper to ask.
    await backend.crash()
    await endDaemonsUnder(backend.isolatedHome)
    endpoint = await backend.start()
    await page.reload()
    await expect(page.locator(TAB)).toHaveCount(1, { timeout: 90_000 })

    // ConnectionOverlay stays open in the top layer for its 1 s minimum display
    // plus exit fade even after the tab and notice render behind it, while the
    // closed <dialog> stays mounted without `open`. Wait for it to leave before
    // measuring and taking screenshots.
    const overlay = page.locator('dialog.ui-connection-overlay')
    await expect(overlay).toHaveCount(1, { timeout: 30_000 })
    await expect(overlay).not.toHaveAttribute('open', { timeout: 30_000 })
    await expect(overlay).toBeHidden()

    // THE THIRD STATE IS UP, which is the state the whole spec is about: the
    // notice is drawn because a row's session could not be judged.
    const notice = page.locator(NOTICE)
    await expect(notice).toBeVisible({ timeout: 60_000 })

    const g = await noticeGeometry(page)
    console.log(`notice geometry: ${JSON.stringify(g)}`)

    // FULL WIDTH. Nothing of the pane is left beside the band — asserted on
    // the band itself rather than on the host that carries it, because the
    // host is a plain div and the painted element is what the person sees.
    expect(
      Math.abs(g.card.left - g.pane.left),
      `the band is inset ${g.card.left - g.pane.left}px on the left: ${JSON.stringify(g)}`,
    ).toBeLessThanOrEqual(FLUSH_PX)
    expect(
      Math.abs(g.pane.right - g.card.right),
      `the band is inset ${g.pane.right - g.card.right}px on the right: ${JSON.stringify(g)}`,
    ).toBeLessThanOrEqual(FLUSH_PX)

    // FLUSH AGAINST THE PANE, on every edge that has something on the other
    // side of it: the pane's own top, and the top of whatever it draws next.
    expect(
      Math.abs(g.card.top - g.pane.top),
      `the band floats ${g.card.top - g.pane.top}px below the pane's top edge: ${JSON.stringify(g)}`,
    ).toBeLessThanOrEqual(FLUSH_PX)
    expect(g.under, `nothing is drawn under the notice: ${JSON.stringify(g)}`).not.toBeNull()
    expect(
      Math.abs(g.under!.rect.top - g.card.bottom),
      `there is a ${g.under!.rect.top - g.card.bottom}px gap under the band (${g.under!.cls}): ${JSON.stringify(g)}`,
    ).toBeLessThanOrEqual(FLUSH_PX)

    // AND IT IS A BAND, NOT THE CARD: a rounded box with its own air below it
    // is what the owner photographed, and it is the kit's rule that buys it
    // back — the surface may place a component and never repaint it.
    expect(g.cardStyle.borderRadius, `the band is still rounded: ${JSON.stringify(g)}`).toBe('0px')
    expect(g.cardStyle.marginBottom, `the band still owns air below it`).toBe('0px')

    // AND A PET CROSSING THE REAL BANNER IS CLIPPED OUT OVER ITS TEXT while
    // remaining painted below the card's bottom edge (nocx-vnmzv). Comparing
    // the painted pixels rather than only the `clip-path` string catches a
    // stacking, coordinate-origin, or polygon bug in the real browser engine.
    const petLayer = page.locator('#app > .pet-layer')
    await expect(petLayer).toBeAttached()
    await expect
      .poll(async () => petLayer.evaluate((el) => getComputedStyle(el).clipPath))
      .toMatch(/^polygon\(/)
    await expect(petLayer.locator('.pet-world')).toBeVisible()

    const probe = await page.evaluate(() => {
      const card = document.querySelector(
        '.pane.active .nocx-unreconciled-notice .ui-status-card',
      ) as HTMLElement
      const desc = card.querySelector('.ui-status-card__desc') as HTMLElement
      const range = document.createRange()
      range.selectNodeContents(desc)
      const textRects = [...range.getClientRects()].filter((r) => r.width > 8 && r.height > 6)
      if (textRects.length === 0) throw new Error('expected visible text rect inside StatusCard')
      const textRect = textRects[textRects.length - 1]
      const cardRect = card.getBoundingClientRect()
      const layer = document.querySelector('#app > .pet-layer') as HTMLElement
      const layerRect = layer.getBoundingClientRect()
      const left = Math.round(textRect.left + Math.min(textRect.width / 2, 120) - 24)
      const width = 48
      const top = Math.round(textRect.top - 2)
      const bottom = Math.round(cardRect.bottom + 32)
      const height = bottom - top

      const style = document.createElement('style')
      style.dataset.petClipProbe = ''
      style.textContent = [
        `#app > .pet-layer .pet-world { transform: translate(${left - layerRect.left}px, ${top - layerRect.top}px) scaleX(1) !important; width: ${width}px !important; height: ${height}px !important; }`,
        `#app > .pet-layer .pet-sprite { width: ${width}px !important; height: ${height}px !important; transform: none !important; background-image: none !important; background-color: rgb(255, 0, 255) !important; visibility: hidden !important; }`,
        '#app > .pet-layer .pet-shadow { visibility: hidden !important; }',
      ].join('\n')
      document.head.appendChild(style)

      return {
        clip: {
          x: Math.max(0, Math.floor(left - 2)),
          y: Math.max(0, Math.floor(top - 2)),
          width: width + 4,
          height: height + 4,
        },
        textZone: {
          left: Math.max(left, textRect.left) + 2,
          top: textRect.top + 2,
          right: Math.min(left + width, textRect.right) - 2,
          bottom: Math.min(textRect.bottom, cardRect.bottom) - 2,
        },
        outsideZone: {
          left: left + 4,
          top: cardRect.bottom + 6,
          right: left + width - 4,
          bottom: bottom - 4,
        },
      }
    })

    const waitTwoFrames = () =>
      page.evaluate(
        () =>
          new Promise<void>((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
          ),
      )

    let diff: {
      textTotal: number
      textChanged: number
      outsideTotal: number
      outsideMagenta: number
    }
    try {
      await expect(overlay).toHaveCount(1)
      await expect(overlay).not.toHaveAttribute('open')
      await expect(overlay).toBeHidden()
      await waitTwoFrames()
      const before = await page.screenshot({ clip: probe.clip, animations: 'allow' })
      await page.evaluate(() => {
        const style = document.querySelector<HTMLStyleElement>('style[data-pet-clip-probe]')!
        style.textContent = (style.textContent ?? '').replace(
          'visibility: hidden !important;',
          'visibility: visible !important;',
        )
      })
      await waitTwoFrames()
      const after = await page.screenshot({ clip: probe.clip, animations: 'allow' })

      diff = await page.evaluate(
        async ({ beforeB64, afterB64, clip, textZone, outsideZone }) => {
          const load = async (b64: string) => {
            // Decode in memory instead of fetch('data:...'): connect-src forbids data: URLs.
            const binary = atob(b64)
            const bytes = new Uint8Array(binary.length)
            for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i)
            const bmp = await createImageBitmap(new Blob([bytes], { type: 'image/png' }))
            try {
              const canvas = document.createElement('canvas')
              canvas.width = bmp.width
              canvas.height = bmp.height
              const ctx = canvas.getContext('2d')!
              ctx.drawImage(bmp, 0, 0)
              return {
                width: bmp.width,
                height: bmp.height,
                data: ctx.getImageData(0, 0, bmp.width, bmp.height).data,
              }
            } finally {
              bmp.close()
            }
          }
          const a = await load(beforeB64)
          const b = await load(afterB64)
          const sx = a.width / clip.width
          const sy = a.height / clip.height
          const bounds = (zone: typeof textZone) => ({
            x0: Math.max(0, Math.ceil((zone.left - clip.x) * sx)),
            y0: Math.max(0, Math.ceil((zone.top - clip.y) * sy)),
            x1: Math.min(a.width, Math.floor((zone.right - clip.x) * sx)),
            y1: Math.min(a.height, Math.floor((zone.bottom - clip.y) * sy)),
          })
          const tz = bounds(textZone)
          const oz = bounds(outsideZone)
          let textTotal = 0
          let textChanged = 0
          for (let y = tz.y0; y < tz.y1; y++) {
            for (let x = tz.x0; x < tz.x1; x++) {
              const i = (y * a.width + x) * 4
              textTotal++
              if (
                Math.abs(b.data[i] - a.data[i]) > 8 ||
                Math.abs(b.data[i + 1] - a.data[i + 1]) > 8 ||
                Math.abs(b.data[i + 2] - a.data[i + 2]) > 8
              ) {
                textChanged++
              }
            }
          }
          let outsideTotal = 0
          let outsideMagenta = 0
          for (let y = oz.y0; y < oz.y1; y++) {
            for (let x = oz.x0; x < oz.x1; x++) {
              const i = (y * a.width + x) * 4
              outsideTotal++
              if (b.data[i] > 220 && b.data[i + 1] < 35 && b.data[i + 2] > 220) {
                outsideMagenta++
              }
            }
          }
          return { textTotal, textChanged, outsideTotal, outsideMagenta }
        },
        {
          beforeB64: before.toString('base64'),
          afterB64: after.toString('base64'),
          clip: probe.clip,
          textZone: probe.textZone,
          outsideZone: probe.outsideZone,
        },
      )
    } finally {
      await page.evaluate(() => {
        document.querySelector('style[data-pet-clip-probe]')?.remove()
      })
    }

    expect(diff.textTotal).toBeGreaterThan(0)
    expect(diff.textChanged, `sprite painted over StatusCard text: ${JSON.stringify(diff)}`).toBe(0)
    expect(diff.outsideTotal).toBeGreaterThan(0)
    expect(
      diff.outsideMagenta / diff.outsideTotal,
      `sprite was not visible below StatusCard: ${JSON.stringify(diff)}`,
    ).toBeGreaterThan(0.9)
  })
})
