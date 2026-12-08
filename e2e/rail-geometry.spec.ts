/**
 * e2e: every slot of the right rail is the same square, and the rail's lower
 * actions stay reachable in a short window (nocx-e6kmg.2, review major 5).
 *
 * WHAT THIS PROVES, as a person does it. On a private backend with its own
 * disposable home, an SSH connection is opened against the upstream sshd
 * fixture and a module is pinned onto the rail, so the measurement covers the
 * built-in views, the bottom actions AND a pinned module — the case the
 * collapse shipped in. Every visible slot is then measured: all of them are
 * one square, and that square is the rail's own width (1 CSS px of tolerance
 * for the device pixel grid). Then the window is made SHORT: the top zone
 * becomes a scroller, the bottom actions keep their size and stay inside the
 * window, and the last slot of the top zone is reachable — the button that
 * used to be squashed instead of scrolled to.
 *
 * WHY A PRIVATE BACKEND. The rail's arrangement is a document per machine's
 * home; pinning a module into a shared stand would leak into every other
 * spec. This one writes its own and takes it with it.
 *
 * NO TIMING ANYWHERE. Every expectation is a waiting matcher on the DOM the
 * action produces — `expect.poll` over `getBoundingClientRect` and
 * `toBeVisible`, never a sleep and never a fixed number of frames.
 */
import { expect, type Page } from '@playwright/test'
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  appReadyForInput,
  bindEndpoint,
  promptReady,
  standalone as base,
  VaultBackend,
  type DisposableRoot,
} from './harness'
import {
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
  type SshdFixture,
} from './sshd-fixture'
import { readStand } from './stand'

/** Lazily: the stand is started by globalSetup, which runs after Playwright
 *  has collected this file. */
const serverBin = () => readStand().server

const HUB = '[data-server-hub]'
const LAUNCHER = '[data-testid="server-launcher"]'
const PIN = '[data-module-pin="services"]'
const PINNED = '[data-server-module="services"]'
const BOTTOM_ZONE = '.activity-bar-bottom'
/** 1 CSS px of tolerance: the device pixel grid rounds a box by a fraction. */
const TOLERANCE = 1

interface SlotBox {
  name: string
  width: number
  height: number
}

const test = base

async function openFromPalette(page: Page, name: string): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator('.quick-connect__search input')
  await expect(search).toBeVisible()
  await search.fill(name)
  await expect(page.locator('.quick-connect__item', { hasText: name })).toBeVisible({
    timeout: 10_000,
  })
  await page.keyboard.press('Enter')
}

/** Wait until the active pane is a live SSH terminal — the moment the server
 *  group has a host. */
async function sshPaneDrawn(page: Page): Promise<void> {
  await expect(page.locator('.nocx-tab[aria-selected="true"]')).toBeVisible({ timeout: 30_000 })
  await expect
    .poll(
      async () =>
        page.evaluate(() => {
          const rows = Array.from(document.querySelectorAll('.pane.active .term-grid-row'))
          return rows.some((row) => (row.textContent ?? '').trim() !== '')
        }),
      { timeout: 60_000 },
    )
    .toBe(true)
}

/** Every visible slot of the rail, with its box. Read once per call, so a
 *  poll compares whole snapshots rather than a value drifting under the test. */
async function slotBoxes(page: Page): Promise<SlotBox[]> {
  return page.evaluate(() => {
    const rail = document.querySelector('.activity-bar') as HTMLElement | null
    if (!rail) return []
    return [...rail.querySelectorAll<HTMLElement>('button')]
      .filter((b) => {
        const r = b.getBoundingClientRect()
        return r.width > 0 && r.height > 0
      })
      .map((b) => {
        const rect = b.getBoundingClientRect()
        const name =
          b.dataset.view ??
          (b.dataset.serverModule ? `module:${b.dataset.serverModule}` : undefined) ??
          (b.dataset.serverHub !== undefined ? 'server-hub' : undefined) ??
          (b.dataset.action ? `action:${b.dataset.action}` : undefined) ??
          (b.dataset.updateIndicator !== undefined ? 'update' : undefined) ??
          b.getAttribute('aria-label') ??
          'slot'
        return { name, width: rect.width, height: rect.height }
      })
  })
}

async function railWidth(page: Page): Promise<number> {
  return page.evaluate(() => {
    const rail = document.querySelector('.activity-bar') as HTMLElement | null
    return rail ? rail.getBoundingClientRect().width : 0
  })
}

/** The one invariant both windows must hold: every slot is the same square,
 *  and that square is the rail's own width. A collapse shows up here as a
 *  single narrower box, and the message names which slot it was. */
async function expectOneSquare(page: Page): Promise<void> {
  await expect
    .poll(
      async () => {
        const boxes = await slotBoxes(page)
        const rail = await railWidth(page)
        if (boxes.length < 4 || rail <= 0) return 'not ready'
        const width = boxes[0].width
        const height = boxes[0].height
        for (const box of boxes) {
          if (Math.abs(box.width - width) > TOLERANCE) {
            return `${box.name} is ${box.width}px wide, the first slot is ${width}px`
          }
          if (Math.abs(box.height - height) > TOLERANCE) {
            return `${box.name} is ${box.height}px tall, the first slot is ${height}px`
          }
          if (Math.abs(box.width - rail) > TOLERANCE) {
            return `${box.name} is ${box.width}px wide but the rail is ${rail}px`
          }
        }
        return 'ok'
      },
      { timeout: 15_000 },
    )
    .toBe('ok')
}

test.use({ viewport: { width: 1280, height: 800 } })

test('every rail slot is one square, and a short window scrolls instead of squashing', async ({
  page,
}) => {
  test.setTimeout(300_000)
  const home: DisposableRoot = { root: mkdtempSync(join(tmpdir(), 'nocx-rail-geometry-')) }
  const backend = new VaultBackend(serverBin(), home)
  let sshd: SshdFixture | null = null
  let profileId: string | null = null
  let endpoint: { port: number; token: string } | null = null
  const profileName = `rail-geometry-${Date.now()}`

  try {
    // The fixture is the FAR machine and gets its own home, so nothing this
    // spec writes for the host lands in the backend's home (and the reverse).
    const farHome = join(home.root, 'ssh-home')
    mkdirSync(farHome, { recursive: true })
    sshd = await startSshd({ home: farHome, cwd: farHome })
    endpoint = await backend.start()
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await promptReady(page)
    await appReadyForInput(page)

    mkdirSync(join(backend.isolatedHome, '.ssh'), { recursive: true, mode: 0o700 })
    writeFileSync(join(backend.isolatedHome, '.ssh', 'known_hosts'), `${sshd.knownHosts}\n`)
    await recordHostMethod(page, endpoint, hostKeyFingerprint(sshd.knownHosts), 'raw')
    const created = await rpc<{ id?: string }>(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: profileName,
      options: {
        host: sshd.host,
        port: sshd.port,
        user: sshd.user,
        keyPath: sshd.userKey,
      },
    })
    profileId = created.id ?? null
    expect(profileId).not.toBeNull()

    await openFromPalette(page, profileName)
    await sshPaneDrawn(page)

    // ── The pinned module is part of the measurement ──────────────────────
    await expect(page.locator(HUB)).toBeVisible({ timeout: 15_000 })
    await page.locator(HUB).click()
    await expect(page.locator(LAUNCHER)).toBeVisible()
    await page.locator(PIN).click()
    await expect(page.locator(PINNED)).toBeVisible()

    // ── A normal window: one square, the rail's width ─────────────────────
    await expectOneSquare(page)
    const normal = await slotBoxes(page)
    // The measurement really covered the three kinds of slot: a built-in
    // view, a bottom action, and the pinned module this defect shipped in.
    expect(normal.some((box) => box.name.startsWith('module:'))).toBe(true)
    expect(normal.some((box) => box.name.startsWith('action:'))).toBe(true)
    expect(normal.some((box) => box.name === 'files' || box.name === 'git')).toBe(true)

    // ── A short window: the top zone scrolls, the floor stays put ─────────
    await page.setViewportSize({ width: 1280, height: 320 })
    // The top zone becomes the scroller — waited on, not assumed.
    await expect
      .poll(
        async () =>
          page.evaluate(() => {
            const zone = document.querySelector('.activity-bar-top') as HTMLElement | null
            return zone ? zone.scrollHeight > zone.clientHeight + 1 : false
          }),
        { timeout: 15_000 },
      )
      .toBe(true)

    // The bottom actions did not shrink, did not leave the window, and are
    // still the same square as the views above them.
    await expectOneSquare(page)
    await expect
      .poll(
        async () =>
          page.evaluate(() => {
            const zone = document.querySelector('.activity-bar-bottom') as HTMLElement | null
            if (!zone) return 'no bottom zone'
            const buttons = [...zone.querySelectorAll<HTMLElement>('button')]
            if (buttons.length === 0) return 'no bottom buttons'
            const viewport = window.innerHeight
            for (const button of buttons) {
              const rect = button.getBoundingClientRect()
              if (rect.bottom > viewport + 1)
                return `${button.dataset.action ?? 'action'} is below the window`
              if (rect.height < 40)
                return `${button.dataset.action ?? 'action'} is ${rect.height}px tall`
            }
            return 'ok'
          }),
        { timeout: 15_000 },
      )
      .toBe('ok')

    // ── The last slot of the top zone is reachable ────────────────────────
    // Scrolling the zone to its end puts the last slot inside the zone's own
    // box. A squashed slot would be here but un-hittable; this is also the
    // half that proves the scroller (not the flex shrank) took the pressure.
    await page.evaluate(() => {
      const zone = document.querySelector('.activity-bar-top') as HTMLElement | null
      if (zone) zone.scrollTop = zone.scrollHeight
    })
    await expect
      .poll(
        async () =>
          page.evaluate(() => {
            const zone = document.querySelector('.activity-bar-top') as HTMLElement | null
            if (!zone) return 'no top zone'
            const buttons = [...zone.querySelectorAll<HTMLElement>('button')]
            const last = buttons[buttons.length - 1]
            if (!last) return 'no top buttons'
            const zoneBox = zone.getBoundingClientRect()
            const box = last.getBoundingClientRect()
            if (box.bottom > zoneBox.bottom + 1 || box.top < zoneBox.top - 1) {
              return 'the last slot is outside the scrolled zone'
            }
            return 'ok'
          }),
        { timeout: 15_000 },
      )
      .toBe('ok')
    await expect(page.locator(BOTTOM_ZONE).locator('button').last()).toBeVisible()

    // And it is the same square after the scroll — the scroller moved the
    // slots, it did not resize them.
    await expectOneSquare(page)
  } finally {
    if (endpoint !== null && profileId !== null) {
      await rpc(page, endpoint, 'profiles.delete', { id: profileId }).catch(() => {})
    }
    backend.stop()
    if (sshd !== null) stopSshd(sshd)
  }
})
